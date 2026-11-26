package unidash

// "unidash schedule" is the scheduler module's rules engine. Each rule is WHEN (a trigger), IF (an
// optional condition) and DO (actions, in order). $SETTING_RULES holds them as a JSON list, or as
// {"rules": [...], "routes": [...], "silences": [...], "quiet": [...]} with how notifications go out
// (below), which the widget's editor writes:
//
//	[{ "id": "r1", "name": "Shut down desk at night", "enabled": true,
//	   "when": { "every": { "n": 1, "unit": "day", "at": ["23:30"], "days": ["mon", "tue", "wed", "thu", "fri"] } },
//	   "if": { "all": [ { "value": "desk/system cpu", "below": 10 }, { "value": "nas/backup running", "isNot": true } ] },
//	   "do": [ { "press": "server/desk-power", "button": "shutdown", "args": { "mode": "soft" }, "retry": 2 },
//	           { "notify": "Desk shut down", "tone": "warn" } ],
//	   "cooldown": "1h", "catchUp": "1h" }]
//
// id is letters, digits, - and _ (default r1, r2… by position); enabled defaults to true.
//
// when is one of:
//
//	{"once": "2026-11-20T08:00"}
//	{"once": {"from": "2026-12-21", "to": "2027-01-06", "at": ["08:00", "20:00"]}}   each day of the period
//	{"every": {"n": 30, "unit": "minute"}}             unit: minute, hour, day, week, month or year
//	  "at": ["07:00", "19:00"]   times of day, for days and longer; for hours the minutes past: [":15"]
//	  "days": ["mon", "fri"]     only on these days; for weeks, the days of each week it runs on
//	  "monthDays": [1, 15, "last"]   for months; a month without a 31st has no run on the 31st
//	  "from": "2026-03-01"       or "2026-03-01T07:00": when it starts, and what n counts from (every 2
//	                             weeks: from's week, then every other one). It also gives the defaults:
//	                             its time for at, its weekday for weeks, its day for months, and for years
//	                             the date, so years need it. Without from, n counts from 1 Jan 2024.
//	  "until": "2027-01-06"      the last day (or a date and time); "for": {"n": 2, "unit": "year"} how
//	                             long after from; "count": 10 runs from from. for and count need from.
//	{"week": {"mon": ["07:00", "18:30"], "sat": ["09:00"]}}   a weekly plan
//	{"data": "desk/system", "for": "5m", "again": "15m"}
//	  fires when its condition becomes true, checked on each message of the feed (and every second, for
//	  conditions on time). "for" makes it wait until the condition has held that long, or that many
//	  messages in a row with {"readings": 3}. It then fires again only after the condition was false in
//	  between, or every "again" while it stays true. Without "if" it fires on every message.
//	{"query": "sum by (unit) (rate({module=\"logs\"} | level=\"error\" [5m]))", "op": ">", "value": 0.1,
//	 "for": "5m", "every": "1m", "again": "1h", "noData": "10m", "resolved": true}
//	  an alert on a LogQL metric query, run through the API (GET /api/query) every "every" (default
//	  1m, at least 15s) over the last 5 minutes, with step = every. Each series (by its labels) is an
//	  alert of its own, on its last value: pending while "value op value" holds (op is >, >=, <, <=,
//	  == or !=), firing once it held for "for" (at once without it), resolved when it no longer holds
//	  or the series goes away. The actions run once for each series that starts firing, again every
//	  "again" while it fires, and with "resolved": true when it's resolved. "noData" fires when the
//	  query returns no series for that long, like a feed gone silent: pair it with
//	  count_over_time({…}[10m]); without op and value, that's all it watches. A query that fails
//	  shows as the rule's problem and is tried again next time; it never fires. Resolved alerts are
//	  shown for an hour. "if" still applies: when it doesn't hold, a firing alert runs nothing.
//
// if, nested to any depth: {"all": [...]}, {"any": [...]}, {"not": {...}}, and
//
//	{"value": "desk/system temps.cpu", "above": 90}   or atLeast, below, atMost, between [a, b], is, isNot,
//	                                                  and "changed": true (since the feed's last message);
//	                                                  several together must all hold; a missing value fails
//	{"stale": "desk/system", "for": "5m"}             no data from the feed for that long: it's offline
//	{"time": {"from": "22:00", "to": "06:00"}}        may wrap past midnight; to is left out
//	{"days": ["sat", "sun"]}
//	{"dates": {"from": "2026-12-21", "to": "2027-01-06"}}
//
// A rule with a time trigger checks its condition when it's due, on the latest message of each feed
// the condition names; the engine follows those feeds live.
//
// do: {"press": "server/desk-power", "button": "shutdown", "args": {"mode": "soft"}, "retry": 2},
// {"wait": "30s"}, {"notify": "Desk shut down", "tone": "warn"} (shown in the widget; tone info, good,
// warn or bad). A failed step ends the run. With "send", a notice goes to a notify module's source
// instead, through its hidden action send:
//
//	{"notify": "Errors on {{.labels.unit}}: {{printf \"%.2f\" .value}}/s", "tone": "bad",
//	 "send": "server/alerts", "channels": "phone,mail", "title": "{{.rule}}"}
//
// which passes title (default the rule's name), text, severity (bad: critical, warn: warning, else
// info), link (for query rules, the server's /explore page with the query) and channels. The notice,
// title and press args are Go templates (text/template) with .labels (a map; a missing label is
// empty), .value, .rule (its name), .state (firing or resolved; empty for other rules) and .query,
// and .noData for a no-data alert. The title they give is put on one line; the others keep their lines.
//
// {"incident": {"title": "Errors on {{.labels.unit}}", "severity": "critical", "page": "platform"}} opens an
// incident on the server (incidents.go): title is a template (default the rule's name), severity critical (the
// default), major or minor, page an escalation chain to page. While the incident the alert is in is open, it joins
// that one instead, and a resolution opens nothing.
//
// With "send": "route", a notice goes through the routes instead: the first whose match fits, then
// the next ones too while a matching route says "continue"; none matching fails the step. Routes,
// silences and the except of quiet hours match labels: the alert's series labels, rule (the rule's
// id) and severity (from the step's tone), each as "value" or "=value", "!=value", "=~regexp" or
// "!~regexp" (the whole value, as in LogQL; a missing label is empty):
//
//	"routes": [{"match": {"severity": "critical", "unit": "=~nginx.*"}, "send": "server/pager",
//	            "channels": "phone", "continue": true},
//	           {"send": "server/alerts", "groupBy": ["unit"], "groupWait": "30s", "groupInterval": "5m",
//	            "repeat": "4h"}]
//
// groupBy or groupWait gather a route's notifications: those with the same groupBy labels (all of
// them, without groupBy) go out together groupWait (default 30s) after the first, as one: "3
// alerts: <titles>", their texts one per line, the highest severity.
// Once a group has gone out, more join the next one, groupInterval (default 5m) after. repeat sends
// a firing alert again that often while it fires; a rule's again then runs its other actions but
// doesn't send through that route.
//
// A route with "chain": "platform" instead of send pages that escalation chain (oncall.go): each
// notification a page of its own, keyed by the rule and the alert's labels, so the same alert again
// joins its open page, and its resolved notice (with "resolved": true on the rule) resolves it.
// Quiet hours don't hold pages: the chain's schedules say who's awake.
//
//	"silences": [{"id": "s1", "match": {"unit": "nginx.service"}, "until": "2026-11-20T08:00",
//	              "comment": "upgrading", "by": "tony"}]
//
// A silence (with at least one matcher) keeps the notices it matches in, widget ones too, until the
// time; their alerts still move on, presses still happen, and the widget shows them as silenced.
//
//	"quiet": [{"from": "22:00", "to": "07:00", "days": ["mon", "tue"], "except": {"severity": "critical"}}]
//
// During quiet hours (past midnight, they belong to the day they start; no days is every day),
// what's sent to notify sources, except what matches except, is held, then goes out when they end
// as one summary for each source and channels, titled "(held during quiet hours)". An alert
// resolved while its firing notice is held is dropped: neither goes out. Widget notices aren't
// held. Groups, repeats and what's held are kept with the engine's state.
//
// cooldown: it runs at most once that often. catchUp: a time rule's run missed while the engine
// wasn't running is made up when it starts again, once, if it was due within that long. And no rule
// starts more than 10 times a minute, whatever its rules say.
//
// Times are the server's local time. A time the clock skips in spring (02:30) runs when it jumps
// (03:00); a time that happens twice in autumn runs once. Minutes and seconds count real time.
//
// Anything not starting with [ is the old format, one rule per line, read into the same rules (it has
// no query rules: LogQL and templates have colons and comparisons of their own):
//
//	every 30m: press server/desk-power wake
//	at 23:30 mon-fri: press server/desk-power shutdown
//	when desk/system temps.cpu > 95 for 3, wait 1h: press server/desk-power shutdown mode=soft
//
// The widget's Run now, Pause, Resume and Skip next buttons are the module's actions, with the
// rule's id as ARG_RULE: "unidash schedule run" and so on tell the running engine through a Unix
// socket in its folder in /tmp, named after a hash of the module's API key, which the engine and its
// actions share. That folder also keeps the engine's state (last runs, pauses, skips, history,
// notices), so it survives the engine restarting when the rules are saved. The state is kept in
// $UNIDASH_STATE instead when the server gives the source that folder, so it survives the server
// restarting too.
//
// It prints its state as one JSON message whenever something changes, for its widget:
// {rules: [{id, name, enabled, paused, kind, sentence, state, next, skip, last, result, ok, problem, def,
// alerts: [{labels, state, since, value, noData, sent}]}], history: [{t, rule, name, why, ok, steps:
// [{step, ok, result}]}], notices: [{t, rule, name, text, tone}], problem, routes, quiet,
// silences: [{id, match, until, comment, by, ends, active}], held}; alerts also have silenced (the
// silence's id) and held (quiet hours hold its notice). A query rule's state is
// firing or pending when one of its alerts is; its alerts are kept with the rest of its state, and
// each one that fires or is resolved goes in the history, as the run it started or on its own.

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
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"text/template"
	"time"
)

const (
	maxRunsPerMinute = 10
	keepHistory      = 50
	keepNotices      = 20
)

// ---- rules as written

type ruleDef struct {
	ID       string  `json:"id"`
	Name     string  `json:"name,omitempty"`
	Enabled  *bool   `json:"enabled,omitempty"`
	When     trigger `json:"when"`
	If       *cond   `json:"if,omitempty"`
	Do       []step  `json:"do"`
	Cooldown string  `json:"cooldown,omitempty"`
	CatchUp  string  `json:"catchUp,omitempty"`
}

type trigger struct {
	Once  *once               `json:"once,omitempty"`
	Every *every              `json:"every,omitempty"` // or, for query rules, how often it runs: "1m"
	Week  map[string][]string `json:"week,omitempty"`
	Data  string              `json:"data,omitempty"`
	For   *hold               `json:"for,omitempty"`
	Again string              `json:"again,omitempty"`

	Query    string   `json:"query,omitempty"` // a LogQL metric query
	Op       string   `json:"op,omitempty"`
	Value    *float64 `json:"value,omitempty"`
	NoData   string   `json:"noData,omitempty"`
	Resolved bool     `json:"resolved,omitempty"`
}

// once is a date and time, or a period with times for each of its days.
type once struct {
	When string   `json:"-"`
	From string   `json:"from,omitempty"`
	To   string   `json:"to,omitempty"`
	At   []string `json:"at,omitempty"`
}

func (o *once) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &o.When)
	}
	type plain once
	return json.Unmarshal(b, (*plain)(o))
}

func (o once) MarshalJSON() ([]byte, error) {
	if o.When != "" {
		return json.Marshal(o.When)
	}
	type plain once
	return json.Marshal(plain(o))
}

type every struct {
	D         string   `json:"-"` // query rules: a duration
	N         int      `json:"n"`
	Unit      string   `json:"unit"`
	At        []string `json:"at,omitempty"`
	Days      []string `json:"days,omitempty"`
	MonthDays []any    `json:"monthDays,omitempty"`
	From      string   `json:"from,omitempty"`
	Until     string   `json:"until,omitempty"`
	For       *span    `json:"for,omitempty"`
	Count     int      `json:"count,omitempty"`
}

func (e *every) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &e.D)
	}
	type plain every
	return json.Unmarshal(b, (*plain)(e))
}

func (e every) MarshalJSON() ([]byte, error) {
	if e.D != "" {
		return json.Marshal(e.D)
	}
	type plain every
	return json.Marshal(plain(e))
}

type span struct {
	N    int    `json:"n"`
	Unit string `json:"unit"`
}

// hold is how long a data rule's condition must hold: a duration, or {"readings": n}.
type hold struct {
	D        string `json:"-"`
	Readings int    `json:"readings,omitempty"`
}

func (h *hold) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &h.D)
	}
	type plain hold
	return json.Unmarshal(b, (*plain)(h))
}

func (h hold) MarshalJSON() ([]byte, error) {
	if h.D != "" {
		return json.Marshal(h.D)
	}
	type plain hold
	return json.Marshal(plain(h))
}

type cond struct {
	All []*cond `json:"all,omitempty"`
	Any []*cond `json:"any,omitempty"`
	Not *cond   `json:"not,omitempty"`

	Value   string    `json:"value,omitempty"` // "feed path.to.field"
	Above   *float64  `json:"above,omitempty"`
	AtLeast *float64  `json:"atLeast,omitempty"`
	Below   *float64  `json:"below,omitempty"`
	AtMost  *float64  `json:"atMost,omitempty"`
	Between []float64 `json:"between,omitempty"`
	Is      any       `json:"is,omitempty"`
	IsNot   any       `json:"isNot,omitempty"`
	Changed bool      `json:"changed,omitempty"`

	Stale string `json:"stale,omitempty"`
	For   string `json:"for,omitempty"`

	Time  *period  `json:"time,omitempty"`
	Days  []string `json:"days,omitempty"`
	Dates *period  `json:"dates,omitempty"`

	kind     string // all, any, not, value, stale, time, days or dates
	feed     string
	path     []string
	forD     time.Duration
	from, to int     // time: minutes of the day; dates: days since 1970
	days     [7]bool // days
}

type period struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type step struct {
	Press    string            `json:"press,omitempty"`
	Button   string            `json:"button,omitempty"`
	Args     map[string]string `json:"args,omitempty"`
	Retry    int               `json:"retry,omitempty"`
	Wait     string            `json:"wait,omitempty"`
	Notify   string            `json:"notify,omitempty"`
	Tone     string            `json:"tone,omitempty"`
	Send     string            `json:"send,omitempty"`     // notify through this source's send action
	Channels string            `json:"channels,omitempty"` // send: which of its channels
	Title    string            `json:"title,omitempty"`    // send: the title
	Incident *incidentStep     `json:"incident,omitempty"` // open an incident on the server (incidents.go)
	wait     time.Duration
	tmpl     map[string]*template.Template // notify, title and press args, as templates
}

// incidentStep opens an incident, or joins the alert to the open one it's in.
type incidentStep struct {
	Title    string `json:"title,omitempty"`    // a template; default the rule's name
	Severity string `json:"severity,omitempty"` // critical (the default), major or minor
	Page     string `json:"page,omitempty"`     // an escalation chain to page (on-call)
}

// ---- rules ready to run

type rule struct {
	ruleDef
	enabled                           bool
	kind                              string    // once, every, week, data or query
	sched                             *schedule // when it runs; nil for data rules
	cooldown, catchUp, again, holdFor time.Duration
	readings                          int // data: messages in a row the condition must hold for
	queryEvery, noData                time.Duration
	feeds                             []string
	sentence                          string
	problem                           string // why it can't run at all
	from                              string // records, setting or slo (schedule_records.go)

	st        ruleState
	next      time.Time // time rules: the next time it's due
	running   bool
	met       bool // data: the condition holds
	caughtUp  bool // a missed run was looked for
	trueSince time.Time
	seen      int         // data: messages in a row that met the condition
	recent    []time.Time // its starts in the last minute, for the loop guard
	held      time.Time   // when the loop guard last held it back

	nextQuery time.Time    // query: when it runs next
	querying  bool         // query: running now
	queryErr  string       // query: why the last one failed
	queued    []alertEvent // query: alerts that came while it ran, to run after
}

// ruleState is what the engine keeps of a rule when it restarts.
type ruleState struct {
	Last     time.Time `json:"last,omitzero"`
	Result   string    `json:"result,omitempty"`
	OK       bool      `json:"ok,omitempty"`
	Paused   bool      `json:"paused,omitempty"`
	Skip     time.Time `json:"skip,omitzero"`      // time rules: the run to leave out
	SkipOnce bool      `json:"skipOnce,omitempty"` // data rules: leave out the next time it fires
	Fired    bool      `json:"fired,omitempty"`    // data rules: fired since the condition became true

	Alerts     map[string]*alert `json:"alerts,omitempty"`     // query rules: by the series' labels
	AlertQuery string            `json:"alertQuery,omitempty"` // the query they're of
}

// alert is one series of a query rule: pending while its condition holds for less than "for",
// then firing, then resolved when it no longer holds.
type alert struct {
	Labels map[string]string `json:"labels"`
	State  string            `json:"state"` // pending, firing or resolved
	Since  time.Time         `json:"since"`
	Value  float64           `json:"value"`
	NoData bool              `json:"noData,omitempty"` // the query returned no series
	Sent   time.Time         `json:"sent,omitzero"`    // when its actions last ran, for again
}

// title is the rule's name, or the start of its sentence.
func (r *rule) title() string {
	if r.Name != "" || len(r.sentence) <= 80 {
		return cmp.Or(r.Name, r.sentence)
	}
	if i := strings.LastIndex(r.sentence[:80], " "); i > 0 {
		return r.sentence[:i] + "…"
	}
	return r.sentence
}

var idRuleRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)

// parseRules reads the rules setting's rules.
func parseRules(text string, loc *time.Location) ([]*rule, error) {
	rules, _, err := parseSetting(text, loc)
	return rules, err
}

// parseSetting reads the rules setting: a JSON list of rules, an object with the rules and how
// notifications go out ({"rules", "routes", "silences", "quiet"}), or the old format. A rule that's
// wrong comes back with its problem and doesn't run, a route, silence or quiet time that's wrong is
// left out with its problem, and the error is for the text as a whole.
func parseSetting(text string, loc *time.Location) ([]*rule, *alerting, error) {
	text = strings.TrimSpace(text)
	al := &alerting{}
	if strings.HasPrefix(text, "{") {
		var set struct {
			Rules                   json.RawMessage
			Routes, Silences, Quiet []json.RawMessage
		}
		if err := decodeStrict([]byte(text), &set); err != nil {
			return nil, nil, fmt.Errorf("the rules setting isn't valid JSON: %v", err)
		}
		al.routes = readList[route]("route", set.Routes, loc, &al.problems)
		al.silences = readList[silence]("silence", set.Silences, loc, &al.problems)
		al.quiet = readList[quiet]("quiet time", set.Quiet, loc, &al.problems)
		if text = cmp.Or(strings.TrimSpace(string(set.Rules)), "[]"); !strings.HasPrefix(text, "[") {
			return nil, nil, errors.New(`"rules" is a list of rules`)
		}
	}
	var defs []ruleDef
	var bad []error
	if strings.HasPrefix(text, "[") {
		var raw []json.RawMessage
		if err := json.Unmarshal([]byte(text), &raw); err != nil {
			return nil, nil, fmt.Errorf("the rules aren't valid JSON: %v", err)
		}
		for i, b := range raw {
			d := ruleDef{ID: fmt.Sprintf("r%d", i+1)}
			err := decodeStrict(b, &d)
			if err != nil {
				json.Unmarshal(b, &struct { // keep its id and name to show the problem against
					ID, Name *string
				}{&d.ID, &d.Name})
			}
			defs, bad = append(defs, d), append(bad, err)
		}
	} else {
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			d, err := textRule(line)
			if err != nil {
				d.Name = line
			}
			defs, bad = append(defs, d), append(bad, err)
		}
	}
	if len(defs) > 5000 {
		return nil, nil, errors.New("more than 5,000 rules")
	}
	rules, ids := []*rule{}, map[string]bool{}
	for i, d := range defs {
		r, err := compile(d, loc)
		if bad[i] != nil {
			err = bad[i]
		} else if ids[d.ID] {
			err = fmt.Errorf("another rule has the id %q", d.ID)
		}
		if err != nil {
			r.problem = clip(err.Error(), 300)
			if r.sentence == "" {
				r.sentence = d.Name
			}
		}
		ids[d.ID] = true
		rules = append(rules, r)
	}
	return rules, al, nil
}

func decodeStrict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// readList reads routes, silences or quiet times, leaving out those that are wrong.
func readList[T any, P interface {
	*T
	check(*time.Location) error
}](what string, list []json.RawMessage, loc *time.Location, problems *[]string) (out []*T) {
	if len(list) > 200 {
		*problems = append(*problems, fmt.Sprintf("more than 200 of %s: the rest are left out", what))
		list = list[:200]
	}
	for i, b := range list {
		p := P(new(T))
		err := decodeStrict(b, p)
		if err == nil {
			err = p.check(loc)
		}
		if err != nil {
			*problems = append(*problems, clip(fmt.Sprintf("%s %d: %v", what, i+1, err), 300))
			continue
		}
		out = append(out, p)
	}
	return out
}

// compile checks a rule and works out what it needs to run. It always returns the rule, to show.
func compile(d ruleDef, loc *time.Location) (*rule, error) {
	r := &rule{ruleDef: d, enabled: d.Enabled == nil || *d.Enabled}
	if !idRuleRe.MatchString(d.ID) {
		return r, fmt.Errorf("bad id %q: use letters, digits, - and _", d.ID)
	}
	if len(d.Name) > 100 {
		return r, errors.New("the name is longer than 100 characters")
	}
	var err error
	if r.cooldown, err = optDuration(d.Cooldown, "cooldown"); err != nil {
		return r, err
	}
	if r.catchUp, err = optDuration(d.CatchUp, "catchUp"); err != nil {
		return r, err
	}
	w := d.When
	qEvery := w.Every != nil && w.Every.D != ""
	kinds := 0
	for _, set := range []bool{w.Once != nil, w.Every != nil && !qEvery, w.Week != nil, w.Data != "", w.Query != ""} {
		if set {
			kinds++
		}
	}
	if kinds != 1 {
		return r, errors.New("when needs one of once, every, week, data or query")
	}
	if w.Data == "" && w.Query == "" && (w.For != nil || w.Again != "") {
		return r, errors.New("for and again (in when) are for data and query rules")
	}
	if w.Query == "" && (qEvery || w.Op != "" || w.Value != nil || w.NoData != "" || w.Resolved) {
		return r, errors.New(`op, value, noData, resolved and every as a time, like "1m", go with query`)
	}
	switch {
	case w.Query != "":
		if err := r.compileQuery(); err != nil {
			return r, err
		}
	case w.Once != nil:
		r.kind, r.sched, err = "once", onceSchedule(w.Once, loc), nil
		if r.sched == nil {
			err = errors.New(`once needs a date and time, like "2026-11-20T08:00", or from, to and at`)
		}
	case w.Every != nil:
		r.kind = "every"
		r.sched, err = everySchedule(w.Every, loc)
	case w.Week != nil:
		r.kind = "week"
		r.sched, err = weekSchedule(w.Week, loc)
	default:
		r.kind = "data"
		if !serverOrAgentFeed(w.Data) {
			return r, fmt.Errorf("data: bad feed %q, it looks like desk/system or server/weather", w.Data)
		}
		r.feeds = []string{w.Data}
		if w.For != nil {
			if w.For.D != "" {
				if r.holdFor, err = optDuration(w.For.D, "for"); err != nil {
					return r, err
				}
			} else if r.readings = w.For.Readings; r.readings < 1 || r.readings > 100_000 {
				return r, errors.New(`for is a time like "5m", or {"readings": n} with n from 1`)
			}
		}
		if r.again, err = optDuration(w.Again, "again"); err != nil {
			return r, err
		}
		if r.catchUp > 0 {
			return r, errors.New("catchUp is for rules that run at set times")
		}
	}
	if err != nil {
		return r, err
	}
	if d.If != nil {
		if err := d.If.compile(loc, 0); err != nil {
			return r, fmt.Errorf("if: %v", err)
		}
		d.If.feedsTo(&r.feeds)
	}
	if len(d.Do) == 0 || len(d.Do) > 20 {
		return r, errors.New("do needs 1 to 20 actions")
	}
	for i := range r.Do {
		if err := r.Do[i].check(); err != nil {
			return r, fmt.Errorf("action %d: %v", i+1, err)
		}
	}
	r.sentence = r.describe()
	return r, nil
}

var queryOps = []string{">", ">=", "<", "<=", "==", "!="}

// compileQuery checks a query rule's trigger.
func (r *rule) compileQuery() error {
	w := r.When
	r.kind, r.queryEvery = "query", time.Minute
	if strings.TrimSpace(w.Query) == "" || len(w.Query) > 2000 {
		return errors.New("query: write a LogQL metric query, up to 2000 characters")
	}
	if w.Every != nil {
		d, err := optDuration(w.Every.D, "every")
		if err != nil || d < 15*time.Second {
			return errors.New(`every (for a query) is how often it runs: a time from 15s, like "1m"`)
		}
		r.queryEvery = d
	}
	if w.Op != "" || w.Value != nil {
		if !slices.Contains(queryOps, w.Op) {
			return errors.New("op is >, >=, <, <=, == or !=")
		}
		if w.Value == nil {
			return errors.New(`value: the number op compares each series with, like "value": 0.1`)
		}
	} else if w.NoData == "" {
		return errors.New(`query needs op and value, like "op": ">", "value": 0.1, or noData, like "noData": "10m"`)
	}
	var err error
	if w.For != nil {
		if w.For.D == "" {
			return errors.New(`for (for a query) is a time, like "5m"`)
		}
		if r.holdFor, err = optDuration(w.For.D, "for"); err != nil {
			return err
		}
	}
	if r.again, err = optDuration(w.Again, "again"); err != nil {
		return err
	}
	if r.noData, err = optDuration(w.NoData, "noData"); err != nil {
		return err
	}
	if r.catchUp > 0 {
		return errors.New("catchUp is for rules that run at set times")
	}
	return nil
}

// serverOrAgentFeed accepts one feed, not "*/<module>".
func serverOrAgentFeed(id string) bool { return validFeed(id) && !strings.HasPrefix(id, "*/") }

func optDuration(s, what string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	d, err := parseDuration(s)
	if err != nil || d <= 0 || d > 400*24*time.Hour {
		return 0, fmt.Errorf("%s: %q isn't a time like 30s, 15m, 2h or 1d", what, s)
	}
	return d, nil
}

func (c *cond) compile(loc *time.Location, depth int) error {
	if depth > 10 {
		return errors.New("conditions nested more than 10 deep")
	}
	set := 0
	for _, k := range []struct {
		on   bool
		kind string
	}{{c.All != nil, "all"}, {c.Any != nil, "any"}, {c.Not != nil, "not"}, {c.Value != "", "value"},
		{c.Stale != "", "stale"}, {c.Time != nil, "time"}, {c.Days != nil, "days"}, {c.Dates != nil, "dates"}} {
		if k.on {
			c.kind = k.kind
			set++
		}
	}
	if set != 1 {
		return errors.New("each condition needs one of all, any, not, value, stale, time, days or dates")
	}
	if c.kind != "stale" && c.For != "" {
		return errors.New("for (in a condition) goes with stale")
	}
	if c.kind != "value" && (c.Above != nil || c.AtLeast != nil || c.Below != nil || c.AtMost != nil || c.Between != nil || c.Is != nil || c.IsNot != nil || c.Changed) {
		return errors.New("comparisons go with value")
	}
	switch c.kind {
	case "all", "any":
		list := c.All
		if c.kind == "any" {
			list = c.Any
		}
		if len(list) == 0 || len(list) > 50 {
			return fmt.Errorf("%s needs 1 to 50 conditions", c.kind)
		}
		for _, x := range list {
			if x == nil {
				return errors.New("an empty condition")
			}
			if err := x.compile(loc, depth+1); err != nil {
				return err
			}
		}
	case "not":
		return c.Not.compile(loc, depth+1)
	case "value":
		feed, path, _ := strings.Cut(strings.TrimSpace(c.Value), " ")
		if !serverOrAgentFeed(feed) {
			return fmt.Errorf(`value: write the feed, a space and the field, like "desk/system temps.cpu", not %q`, c.Value)
		}
		c.feed = feed
		if path = strings.TrimSpace(path); path != "" {
			c.path = strings.Split(path, ".")
		}
		if c.Above == nil && c.AtLeast == nil && c.Below == nil && c.AtMost == nil && c.Between == nil && c.Is == nil && c.IsNot == nil && !c.Changed {
			return errors.New("value needs a comparison: above, atLeast, below, atMost, between, is, isNot or changed")
		}
		if c.Between != nil && (len(c.Between) != 2 || c.Between[0] > c.Between[1]) {
			return errors.New("between needs [low, high]")
		}
	case "stale":
		if !serverOrAgentFeed(c.Stale) {
			return fmt.Errorf("stale: bad feed %q", c.Stale)
		}
		d, err := optDuration(c.For, "for")
		if err != nil || d == 0 {
			return errors.New(`stale needs "for": how long without data, like "5m"`)
		}
		c.forD = d
	case "time":
		a, err1 := clockOf(c.Time.From)
		b, err2 := clockOf(c.Time.To)
		if err1 != nil || err2 != nil || a == b {
			return errors.New(`time needs from and to, like "22:00" and "06:00"`)
		}
		c.from, c.to = a.h*60+a.m, b.h*60+b.m
	case "days":
		var err error
		if c.days, err = weekdaySet(c.Days); err != nil || len(c.Days) == 0 {
			return errors.New("days needs some of mon, tue, wed, thu, fri, sat and sun")
		}
	case "dates":
		a, err1 := time.Parse(time.DateOnly, c.Dates.From)
		b, err2 := time.Parse(time.DateOnly, c.Dates.To)
		if err1 != nil || err2 != nil || b.Before(a) {
			return errors.New(`dates needs from and to, like "2026-12-21" and "2027-01-06"`)
		}
		c.from, c.to = int(a.Unix()/86400), int(b.Unix()/86400)
	}
	return nil
}

// feedsTo adds the feeds the condition reads.
func (c *cond) feedsTo(feeds *[]string) {
	for _, x := range append(append(slices.Clone(c.All), c.Any...), c.Not) {
		if x != nil {
			x.feedsTo(feeds)
		}
	}
	for _, f := range []string{c.feed, c.Stale} {
		if f != "" && !slices.Contains(*feeds, f) {
			*feeds = append(*feeds, f)
		}
	}
}

var (
	buttonRe   = regexp.MustCompile(`^server/[a-z0-9][a-z0-9-]{0,63}$`)
	channelsRe = regexp.MustCompile(`^[A-Za-z0-9_-]+( *, *[A-Za-z0-9_-]+)*$`)
)

func (s *step) check() error {
	n := 0
	for _, set := range []bool{s.Press != "", s.Wait != "", s.Notify != "", s.Incident != nil} {
		if set {
			n++
		}
	}
	if s.Notify == "" && (s.Send != "" || s.Channels != "" || s.Title != "") {
		return errors.New("send, channels and title go with notify")
	}
	switch {
	case n != 1:
		return errors.New("each action is one of press, wait, notify or incident")
	case s.Incident != nil:
		switch in := s.Incident; {
		case in.Severity != "" && !slices.Contains(incidentSeverities, in.Severity):
			return errors.New("incident: severity is critical, major or minor")
		case len(in.Title) > 200:
			return errors.New("incident: title: at most 200 characters")
		case in.Page != "" && !nameRe.MatchString(in.Page):
			return errors.New(`incident: page is an escalation chain's name, like "platform"`)
		}
		if err := s.parse("title", s.Incident.Title); err != nil {
			return fmt.Errorf("incident: %v", err)
		}
	case s.Press != "":
		if !buttonRe.MatchString(s.Press) || !nameRe.MatchString(s.Button) {
			return errors.New(`press needs a server source, like "server/desk-power", and a button, like "shutdown"`)
		}
		if s.Retry < 0 || s.Retry > 5 {
			return errors.New("retry is 0 to 5")
		}
		for k, v := range s.Args {
			if err := s.parse("args."+k, v); err != nil {
				return err
			}
		}
		return checkArgs(s.Args)
	case s.Wait != "":
		d, err := optDuration(s.Wait, "wait")
		if err != nil || d > 24*time.Hour {
			return errors.New(`wait needs a time up to a day, like "30s" or "5m"`)
		}
		s.wait = d
	default:
		if len(s.Notify) > 300 {
			return errors.New("notify: at most 300 characters")
		}
		if !slices.Contains([]string{"", "info", "good", "warn", "bad"}, s.Tone) {
			return errors.New("tone is info, good, warn or bad")
		}
		switch {
		case s.Send != "" && s.Send != "route" && !buttonRe.MatchString(s.Send):
			return errors.New(`send is a server source of the notify module, like "server/alerts", or "route"`)
		case s.Send == "route" && s.Channels != "":
			return errors.New("channels go with a source: routes choose their own")
		case s.Send == "" && (s.Channels != "" || s.Title != ""):
			return errors.New("channels and title go with send")
		case s.Channels != "" && (len(s.Channels) > 200 || !channelsRe.MatchString(s.Channels)):
			return errors.New(`channels are names with commas between them, like "phone,mail"`)
		case len(s.Title) > 200:
			return errors.New("title: at most 200 characters")
		}
		if err := s.parse("notify", s.Notify); err != nil {
			return err
		}
		if err := s.parse("title", s.Title); err != nil {
			return err
		}
	}
	if s.Button != "" || s.Args != nil || s.Retry != 0 || s.Tone != "" && s.Notify == "" {
		return errors.New("button, args and retry go with press, tone with notify")
	}
	return nil
}

// parse reads a step's text as a template; what has no {{ stays as it is.
func (s *step) parse(name, text string) error {
	if !strings.Contains(text, "{{") {
		return nil
	}
	t, err := template.New(name).Option("missingkey=zero").Parse(text)
	if err != nil {
		return fmt.Errorf("%s: the template doesn't read: %v", name, strings.TrimPrefix(err.Error(), "template: "))
	}
	if s.tmpl == nil {
		s.tmpl = map[string]*template.Template{}
	}
	s.tmpl[name] = t
	return nil
}

// render fills in one of the step's texts with what fired the rule: the title on one line, the others
// keeping their line breaks, without the spaces templates leave around them.
func (s *step) render(name, text string, vars map[string]any) (string, error) {
	if t := s.tmpl[name]; t != nil {
		var b capped
		if err := t.Execute(&b, vars); err != nil {
			return "", fmt.Errorf("%s: %v", name, strings.TrimPrefix(err.Error(), "template: "))
		}
		text = b.String()
	}
	if name == "title" {
		return clip(strings.Join(strings.Fields(text), " "), 1024), nil
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r", ""), "\n")
	for i, l := range lines {
		lines[i] = strings.Join(strings.Fields(l), " ")
	}
	return clip(strings.TrimSpace(strings.Join(lines, "\n")), 4096), nil // what actions take as arguments
}

// capped stops a template that writes too much.
type capped struct{ strings.Builder }

func (c *capped) Write(p []byte) (int, error) {
	if c.Len()+len(p) > 4096 {
		return 0, errors.New("it writes more than 4096 characters")
	}
	return c.Builder.Write(p)
}

// ---- when time rules run

// schedule says when a time rule runs: every step from anchor (seconds and minutes, which count
// real time), or at the times of day that on returns for each day (a date at midnight UTC).
type schedule struct {
	loc        *time.Location
	step       time.Duration
	anchor     time.Time
	weekdays   [7]bool // step: the days it runs on
	on         func(day time.Time) []clock
	start, end time.Time // no runs before start or after end; zero is no limit
}

type clock struct{ h, m int }

// next returns the first run after the time given, or zero if there's none.
func (s *schedule) next(after time.Time) time.Time {
	if after.Before(s.start) {
		after = s.start.Add(-time.Nanosecond)
	}
	if !s.end.IsZero() && !after.Before(s.end) {
		return time.Time{}
	}
	var t time.Time
	if s.step > 0 {
		for range 10 {
			t = s.anchor
			if !after.Before(t) {
				t = t.Add((after.Sub(t)/s.step + 1) * s.step)
			}
			if s.weekdays[t.In(s.loc).Weekday()] {
				break
			}
			after, t = wall(dateOf(t.In(s.loc)).AddDate(0, 0, 1), clock{}, s.loc).Add(-time.Nanosecond), time.Time{} // on to the next day
		}
	} else {
		d := dateOf(after.In(s.loc))
	days:
		for range 40_000 { // over a hundred years
			for _, c := range s.on(d) {
				if t = wall(d, c, s.loc); t.After(after) {
					break days
				}
			}
			t, d = time.Time{}, d.AddDate(0, 0, 1)
			if !s.end.IsZero() && wall(d, clock{}, s.loc).After(s.end) {
				break
			}
		}
	}
	if !s.end.IsZero() && t.After(s.end) {
		return time.Time{}
	}
	return t
}

// last returns the latest run in (now-window, now], or zero.
func (s *schedule) last(now time.Time, window time.Duration) (p time.Time) {
	for t, i := s.next(now.Add(-window)), 0; !t.IsZero() && !t.After(now) && i < 100_000; t, i = s.next(t), i+1 {
		p = t
	}
	return p
}

// wall is a time of day on a date. One the clock skips going forward is when it jumps.
func wall(day time.Time, c clock, loc *time.Location) time.Time {
	t := time.Date(day.Year(), day.Month(), day.Day(), c.h, c.m, 0, 0, loc)
	if t.Hour() != c.h || t.Minute() != c.m {
		t, _ = t.ZoneBounds()
	}
	return t
}

// dateOf is t's date as midnight UTC, for counting days.
func dateOf(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func daysBetween(a, b time.Time) int { return int(b.Sub(a) / (24 * time.Hour)) }

func mod(a, n int) int { return (a%n + n) % n }

func lastDay(d time.Time) bool { return d.AddDate(0, 0, 1).Day() == 1 }

// localParts reads "2026-11-20" or "2026-11-20T08:00" (or with a space) as a date and a time of day.
func localParts(s string) (day time.Time, c clock, hasTime bool, err error) {
	if d, err := time.Parse(time.DateOnly, s); err == nil {
		return d, clock{}, false, nil
	}
	if d, err := time.Parse("2006-01-02T15:04", strings.Replace(s, " ", "T", 1)); err == nil {
		return dateOf(d), clock{d.Hour(), d.Minute()}, true, nil
	}
	return day, c, false, fmt.Errorf("%q isn't a date like 2026-11-20 or a date and time like 2026-11-20T08:00", s)
}

// whenOf reads a date, or a date and time, as a time in loc; hasTime says which it was.
func whenOf(s string, loc *time.Location) (time.Time, bool, error) {
	day, c, hasTime, err := localParts(s)
	if err != nil {
		return time.Time{}, false, err
	}
	return wall(day, c, loc), hasTime, nil
}

var clockRe = regexp.MustCompile(`^(\d{1,2}):(\d{2})(?::\d{2})?$`)

func clockOf(s string) (clock, error) {
	m := clockRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return clock{}, fmt.Errorf("%q isn't a time of day like 07:30", s)
	}
	h, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	if h > 23 || mi > 59 {
		return clock{}, fmt.Errorf("there's no time of day %s", s)
	}
	return clock{h, mi}, nil
}

func clocksOf(list []string) ([]clock, error) {
	var out []clock
	for _, s := range list {
		c, err := clockOf(s)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b clock) int { return (a.h*60 + a.m) - (b.h*60 + b.m) })
	return out, nil
}

var dayKeys = [7]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

func weekdaySet(list []string) (set [7]bool, err error) {
	for _, s := range list {
		i := slices.Index(dayKeys[:], strings.ToLower(s))
		if i < 0 {
			return set, fmt.Errorf("unknown day %q: use mon, tue, wed, thu, fri, sat or sun", s)
		}
		set[i] = true
	}
	return set, nil
}

func onceSchedule(o *once, loc *time.Location) *schedule {
	if o.When != "" {
		day, c, hasTime, err := localParts(o.When)
		if err != nil || !hasTime || o.From != "" || o.At != nil {
			return nil
		}
		t := wall(day, c, loc)
		return &schedule{loc: loc, start: t, end: t, on: func(d time.Time) []clock {
			if d.Equal(day) {
				return []clock{c}
			}
			return nil
		}}
	}
	from, ft, err1 := whenOf(o.From, loc)
	to, tt, err2 := whenOf(o.To, loc)
	times, err3 := clocksOf(o.At)
	if err1 != nil || err2 != nil || err3 != nil || ft || tt || to.Before(from) || len(times) == 0 {
		return nil
	}
	return &schedule{loc: loc, start: from, end: endOfDay(to, loc), on: func(time.Time) []clock { return times }}
}

func endOfDay(t time.Time, loc *time.Location) time.Time {
	return wall(dateOf(t.In(loc)).AddDate(0, 0, 1), clock{}, loc).Add(-time.Nanosecond)
}

func weekSchedule(plan map[string][]string, loc *time.Location) (*schedule, error) {
	var byDay [7][]clock
	any := false
	for day, list := range plan {
		i := slices.Index(dayKeys[:], day)
		if i < 0 {
			return nil, fmt.Errorf("week: unknown day %q: use mon, tue, wed, thu, fri, sat or sun", day)
		}
		c, err := clocksOf(list)
		if err != nil {
			return nil, fmt.Errorf("week: %v", err)
		}
		byDay[i], any = c, any || len(c) > 0
	}
	if !any {
		return nil, errors.New("week needs a time on at least one day")
	}
	return &schedule{loc: loc, on: func(d time.Time) []clock { return byDay[d.Weekday()] }}, nil
}

var units = map[string]time.Duration{"second": time.Second, "minute": time.Minute, "hour": time.Hour,
	"day": 24 * time.Hour, "week": 7 * 24 * time.Hour, "month": 0, "year": 0}

// addSpan adds n units to t on the calendar (days, months and years) or the clock (the rest).
func addSpan(t time.Time, n int, unit string) time.Time {
	switch unit {
	case "day":
		return t.AddDate(0, 0, n)
	case "week":
		return t.AddDate(0, 0, 7*n)
	case "month":
		return t.AddDate(0, n, 0)
	case "year":
		return t.AddDate(n, 0, 0)
	}
	return t.Add(time.Duration(n) * units[unit])
}

func everySchedule(e *every, loc *time.Location) (*schedule, error) {
	if _, ok := units[e.Unit]; !ok {
		return nil, fmt.Errorf("every: unknown unit %q: use minute, hour, day, week, month or year", e.Unit)
	}
	if e.N < 1 || e.N > 1000 || e.Unit == "year" && e.N > 100 {
		return nil, errors.New("every: n is 1 to 1000 (100 for years)")
	}
	s := &schedule{loc: loc}
	anchor := time.Date(2024, 1, 1, 0, 0, 0, 0, loc) // a Monday
	if e.From != "" {
		var err error
		if anchor, _, err = whenOf(e.From, loc); err != nil {
			return nil, fmt.Errorf("from: %v", err)
		}
		s.start = anchor
	}
	days, err := weekdaySet(e.Days)
	if err != nil {
		return nil, err
	}
	anyDays := len(e.Days) > 0
	allowed := func(d time.Time) bool { return !anyDays || days[d.Weekday()] }
	la := anchor.In(loc)
	ad := dateOf(la)
	if len(e.MonthDays) > 0 && e.Unit != "month" {
		return nil, errors.New("monthDays go with every month")
	}
	switch e.Unit {
	case "second", "minute":
		if len(e.At) > 0 {
			return nil, errors.New("at goes with hours and longer")
		}
		s.step, s.anchor = time.Duration(e.N)*units[e.Unit], anchor
		for i := range s.weekdays {
			s.weekdays[i] = !anyDays || days[i]
		}
	case "hour":
		mins := []int{la.Minute()}
		if len(e.At) > 0 {
			mins = nil
			for _, a := range e.At {
				m, err := strconv.Atoi(strings.TrimPrefix(a, ":"))
				if !strings.HasPrefix(a, ":") || err != nil || m < 0 || m > 59 {
					return nil, fmt.Errorf(`every hour: at is minutes past the hour, like ":15", not %q`, a)
				}
				if !slices.Contains(mins, m) {
					mins = append(mins, m)
				}
			}
			slices.Sort(mins)
		}
		s.on = func(d time.Time) (out []clock) {
			if !allowed(d) {
				return nil
			}
			base := daysBetween(ad, d)*24 - la.Hour()
			for h := range 24 {
				if mod(base+h, e.N) == 0 {
					for _, m := range mins {
						out = append(out, clock{h, m})
					}
				}
			}
			return out
		}
	default:
		times := []clock{{la.Hour(), la.Minute()}}
		if len(e.At) > 0 {
			if times, err = clocksOf(e.At); err != nil {
				return nil, err
			}
		}
		var ok func(d time.Time) bool
		switch e.Unit {
		case "day":
			ok = func(d time.Time) bool { return mod(daysBetween(ad, d), e.N) == 0 && allowed(d) }
		case "week":
			if !anyDays {
				days[ad.Weekday()] = true
			}
			monday := func(d time.Time) time.Time { return d.AddDate(0, 0, -mod(int(d.Weekday())-1, 7)) }
			ok = func(d time.Time) bool {
				return mod(daysBetween(monday(ad), monday(d))/7, e.N) == 0 && days[d.Weekday()]
			}
		case "month":
			mdays := []any{float64(ad.Day())}
			if len(e.MonthDays) > 0 {
				mdays = e.MonthDays
			}
			for _, md := range mdays {
				if n, isNum := md.(float64); md != "last" && (!isNum || n < 1 || n > 31 || n != float64(int(n))) {
					return nil, fmt.Errorf(`monthDays are 1 to 31 or "last", not %v`, md)
				}
			}
			ok = func(d time.Time) bool {
				if mod((d.Year()-ad.Year())*12+int(d.Month()-ad.Month()), e.N) != 0 || !allowed(d) {
					return false
				}
				return slices.ContainsFunc(mdays, func(md any) bool { return md == float64(d.Day()) || md == "last" && lastDay(d) })
			}
		case "year":
			if e.From == "" {
				return nil, errors.New("every year needs from: the date it runs on")
			}
			ok = func(d time.Time) bool {
				return mod(d.Year()-ad.Year(), e.N) == 0 && d.Month() == ad.Month() && d.Day() == ad.Day() && allowed(d)
			}
		}
		s.on = func(d time.Time) []clock {
			if ok(d) {
				return times
			}
			return nil
		}
	}
	if e.Until != "" {
		t, hasTime, err := whenOf(e.Until, loc)
		if err != nil {
			return nil, fmt.Errorf("until: %v", err)
		}
		if !hasTime {
			t = endOfDay(t, loc)
		}
		s.end = t
	}
	if (e.For != nil || e.Count != 0) && e.From == "" {
		return nil, errors.New("for and count need from: when it starts")
	}
	if e.For != nil {
		if _, ok := units[e.For.Unit]; !ok || e.For.N < 1 || e.For.N > 1000 {
			return nil, errors.New(`for is like {"n": 2, "unit": "year"}`)
		}
		if end := addSpan(anchor, e.For.N, e.For.Unit).Add(-time.Nanosecond); s.end.IsZero() || end.Before(s.end) {
			s.end = end
		}
	}
	if e.Count < 0 || e.Count > 10_000 {
		return nil, errors.New("count is 1 to 10000")
	}
	if e.Count > 0 { // the end is the last of its runs
		t := s.start.Add(-time.Nanosecond)
		for i := 0; i < e.Count && (i == 0 || !t.IsZero()); i++ {
			t = s.next(t)
		}
		if !t.IsZero() && (s.end.IsZero() || t.Before(s.end)) {
			s.end = t
		}
	}
	return s, nil
}

// ---- the old text format

var (
	pressRe = regexp.MustCompile(`^press\s+(server/[a-z0-9][a-z0-9-]*)\s+([a-z0-9][a-z0-9-]*)((?:\s+[a-z0-9_]+=\S*)*)$`)
	atRe    = regexp.MustCompile(`^at\s+(\d{1,2}):(\d{2})(?:\s+(.+))?$`)
	whenRe  = regexp.MustCompile(`^when\s+(\S+)\s+(\S+)\s*(>=|<=|!=|>|<|=)\s*(.+?)(?:\s+for\s+(\d+))?(?:\s*,\s*wait\s+(\S+))?$`)
)

// textRule reads a rule in the old format into the JSON one.
func textRule(line string) (ruleDef, error) {
	sum := sha256.Sum256([]byte(line))
	d := ruleDef{ID: "t" + hex.EncodeToString(sum[:4])} // stays with the rule when lines move
	trigger, do, ok := strings.Cut(line, ":")
	if strings.HasPrefix(line, "at ") { // the time has a colon too
		if i := strings.Index(line, ": "); i >= 0 {
			trigger, do, ok = line[:i], line[i+1:], true
		}
	}
	if !ok {
		return d, errors.New("write the trigger, a colon, then what to press")
	}
	m := pressRe.FindStringSubmatch(strings.TrimSpace(do))
	if m == nil {
		return d, errors.New("after the colon write: press server/<source> <button> [name=value ...]")
	}
	press := step{Press: m[1], Button: m[2]}
	for _, kv := range strings.Fields(m[3]) {
		k, v, _ := strings.Cut(kv, "=")
		if press.Args == nil {
			press.Args = map[string]string{}
		}
		press.Args[k] = v
	}
	d.Do = []step{press}
	trigger = strings.TrimSpace(trigger)
	switch {
	case strings.HasPrefix(trigger, "every "):
		dur, err := parseDuration(strings.TrimSpace(trigger[6:]))
		if err != nil || dur < time.Second {
			return d, errors.New("every needs a time of a second or more, like 30s, 15m, 2h or 1d")
		}
		e := &every{N: int(dur / time.Second), Unit: "second"}
		if dur%time.Hour == 0 {
			e.N, e.Unit = int(dur/time.Hour), "hour"
		} else if dur%time.Minute == 0 {
			e.N, e.Unit = int(dur/time.Minute), "minute"
		}
		d.When.Every = e
	case strings.HasPrefix(trigger, "at "):
		m := atRe.FindStringSubmatch(trigger)
		if m == nil {
			return d, errors.New("write at HH:MM, then optionally days like mon-fri or sat,sun")
		}
		h, _ := strconv.Atoi(m[1])
		mi, _ := strconv.Atoi(m[2])
		if h > 23 || mi > 59 {
			return d, errors.New("no such time of day")
		}
		e := &every{N: 1, Unit: "day", At: []string{fmt.Sprintf("%02d:%02d", h, mi)}}
		if days := m[3]; days != "" && days != "daily" {
			var set [7]bool
			for _, part := range strings.Split(days, ",") {
				from, to, isRange := strings.Cut(strings.TrimSpace(part), "-")
				a, b := slices.Index(dayKeys[:], from), slices.Index(dayKeys[:], to)
				if !isRange {
					b = a
				}
				if a < 0 || b < 0 {
					return d, fmt.Errorf("unknown days %q: use mon, tue, wed, thu, fri, sat, sun, ranges like mon-fri, or daily", part)
				}
				for i := a; ; i = (i + 1) % 7 {
					set[i] = true
					if i == b {
						break
					}
				}
			}
			for i := range 7 {
				if day := (i + 1) % 7; set[day] { // Monday first
					e.Days = append(e.Days, dayKeys[day])
				}
			}
		}
		d.When.Every = e
	case strings.HasPrefix(trigger, "when "):
		m := whenRe.FindStringSubmatch(trigger)
		if m == nil || !serverOrAgentFeed(m[1]) {
			return d, errors.New("write: when <feed> <field> <comparison> <value>, like when desk/system temps.cpu > 95")
		}
		c := &cond{Value: m[1] + " " + m[2]}
		str := strings.Trim(m[4], `"`)
		n, err := strconv.ParseFloat(str, 64)
		isNum := err == nil
		if !isNum && m[3] != "=" && m[3] != "!=" {
			return d, errors.New("only = and != compare text; the others need a number")
		}
		var v any = str
		if isNum {
			v = n
		}
		switch m[3] {
		case ">":
			c.Above = &n
		case ">=":
			c.AtLeast = &n
		case "<":
			c.Below = &n
		case "<=":
			c.AtMost = &n
		case "=":
			c.Is = v
		case "!=":
			c.IsNot = v
		}
		d.When.Data, d.If = m[1], c
		if m[5] != "" {
			times, _ := strconv.Atoi(m[5])
			if times < 1 || times > 100_000 {
				return d, errors.New("for needs a count from 1 up")
			}
			if times > 1 {
				d.When.For = &hold{Readings: times}
			}
		}
		if m[6] != "" {
			if _, err := parseDuration(m[6]); err != nil {
				return d, errors.New("wait needs a time like 10m or 1h")
			}
			d.Cooldown = m[6]
		}
	default:
		return d, errors.New("start with every, at or when")
	}
	return d, nil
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

// ---- rules in plain English

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return strconv.Itoa(n) + " " + unit + "s"
}

// andList joins "a", "a and b", "a, b and c".
func andList(parts []string) string {
	if len(parts) < 2 {
		return strings.Join(parts, "")
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

func human(d time.Duration) string {
	var parts []string
	for _, u := range []struct {
		d    time.Duration
		name string
	}{{24 * time.Hour, "day"}, {time.Hour, "hour"}, {time.Minute, "minute"}, {time.Second, "second"}} {
		if n := int(d / u.d); n > 0 {
			parts = append(parts, plural(n, u.name))
			d -= time.Duration(n) * u.d
		}
	}
	return strings.Join(parts, " ")
}

// daysText is "weekdays" or the days, Monday first.
func daysText(set [7]bool, weekdayWord string) string {
	if set == [7]bool{false, true, true, true, true, true, false} {
		return weekdayWord
	}
	var names []string
	for i := range 7 {
		if d := (i + 1) % 7; set[d] {
			names = append(names, time.Weekday(d).String()[:3])
		}
	}
	return andList(names)
}

func timesText(list []string) string {
	var out []string
	for _, s := range list {
		if c, err := clockOf(s); err == nil {
			out = append(out, fmt.Sprintf("%02d:%02d", c.h, c.m))
		} else {
			out = append(out, s)
		}
	}
	return andList(out)
}

func dateText(s string) string {
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t.Format("2 Jan 2006")
	}
	if d, c, hasTime, err := localParts(s); err == nil && hasTime {
		return d.Format("2 Jan 2006") + fmt.Sprintf(" at %02d:%02d", c.h, c.m)
	}
	return s
}

func ordinal(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		suffix = [10]string{"th", "st", "nd", "rd", "th", "th", "th", "th", "th", "th"}[n%10]
	}
	return strconv.Itoa(n) + suffix
}

func valueText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case nil:
		return "null"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func (r *rule) describe() string {
	w := r.When
	var b strings.Builder
	switch r.kind {
	case "once":
		if o := w.Once; o.When != "" {
			d, c, _, _ := localParts(o.When)
			b.WriteString("Once on " + d.Format("Mon 2 Jan 2006") + fmt.Sprintf(" at %02d:%02d", c.h, c.m))
		} else {
			b.WriteString("Every day from " + dateText(o.From) + " to " + dateText(o.To) + " at " + timesText(o.At))
		}
	case "every":
		b.WriteString(everyText(w.Every))
	case "week":
		var parts []string
		for i := range 7 {
			if d := dayKeys[(i+1)%7]; len(w.Week[d]) > 0 {
				parts = append(parts, time.Weekday((i + 1) % 7).String()[:3]+" at "+timesText(w.Week[d]))
			}
		}
		b.WriteString("Every " + strings.Join(parts, ", "))
	case "data":
		switch {
		case r.If == nil:
			b.WriteString("Whenever " + w.Data + " sends data")
		case slices.Contains(condFeeds(r.If), w.Data):
			b.WriteString("When " + r.If.text(true))
		default:
			b.WriteString("When " + w.Data + " sends data, if " + r.If.text(true))
		}
		if r.holdFor > 0 {
			b.WriteString(" for " + human(r.holdFor))
		} else if r.readings > 1 {
			b.WriteString(fmt.Sprintf(" for %d readings in a row", r.readings))
		}
		if r.again > 0 {
			b.WriteString(", again every " + human(r.again) + " while it lasts")
		}
	case "query":
		b.WriteString("When " + w.Query)
		if w.Op != "" {
			b.WriteString(" " + w.Op + " " + valueText(*w.Value))
			if r.holdFor > 0 {
				b.WriteString(" for " + human(r.holdFor))
			}
			if r.noData > 0 {
				b.WriteString(", or it returns nothing for " + human(r.noData))
			}
		} else {
			b.WriteString(" returns nothing for " + human(r.noData))
		}
		b.WriteString(" (checked every " + human(r.queryEvery) + ")")
		if r.again > 0 {
			b.WriteString(", again every " + human(r.again) + " while it fires")
		}
		if w.Resolved {
			b.WriteString(", and when it's resolved")
		}
	}
	if r.If != nil && r.kind != "data" {
		b.WriteString(", if " + r.If.text(true))
	}
	var do []string
	for _, s := range r.Do {
		do = append(do, s.text())
	}
	b.WriteString(", " + strings.Join(do, ", then "))
	if r.cooldown > 0 {
		b.WriteString(" (at most once every " + human(r.cooldown) + ")")
	}
	return b.String()
}

func condFeeds(c *cond) (out []string) {
	c.feedsTo(&out)
	return out
}

func everyText(e *every) string {
	unit := e.Unit
	what := "Every " + unit
	if e.N > 1 {
		what = "Every " + plural(e.N, unit)
	}
	days, _ := weekdaySet(e.Days)
	on := ""
	if len(e.Days) > 0 {
		on = " on " + daysText(days, "weekdays")
	}
	at := ""
	if len(e.At) > 0 {
		at = " at " + timesText(e.At)
	}
	from, _, _ := whenOf(e.From, time.UTC)
	switch unit {
	case "hour":
		if len(e.At) > 0 {
			at = " at " + andList(e.At)
		}
		what += at + on
	case "day":
		if e.N == 1 && len(e.Days) > 0 {
			what = "Every " + daysText(days, "weekday")
		} else {
			what += on
		}
		what += at
	case "week":
		if len(e.Days) == 0 && e.From != "" {
			on = " on " + from.Weekday().String()[:3]
		}
		what += on + at
	case "month":
		var mds []string
		for _, md := range e.MonthDays {
			if n, ok := md.(float64); ok {
				mds = append(mds, ordinal(int(n)))
			} else {
				mds = append(mds, "last day")
			}
		}
		if len(mds) > 0 {
			what += " on the " + andList(mds)
		} else if e.From != "" {
			what += " on the " + ordinal(from.Day())
		}
		what += on + at
	case "year":
		what += " on " + from.Format("2 Jan") + on + at
	default:
		what += on
	}
	if e.From != "" {
		what += ", from " + dateText(e.From)
	}
	if e.Until != "" {
		what += ", until " + dateText(e.Until)
	}
	if e.For != nil {
		what += ", for " + plural(e.For.N, e.For.Unit)
	}
	if e.Count > 0 {
		what += ", " + plural(e.Count, "time")
	}
	return what
}

// text is the condition in words; top leaves out the brackets around a group.
func (c *cond) text(top bool) string {
	group := func(list []*cond, word string) string {
		var parts []string
		for _, x := range list {
			parts = append(parts, x.text(len(list) == 1))
		}
		s := strings.Join(parts, " "+word+" ")
		if !top && len(list) > 1 {
			s = "(" + s + ")"
		}
		return s
	}
	switch c.kind {
	case "all":
		return group(c.All, "and")
	case "any":
		return group(c.Any, "or")
	case "not":
		return "not " + c.Not.text(false)
	case "value":
		var parts []string
		for _, x := range []struct {
			v    *float64
			word string
		}{{c.Above, "is above"}, {c.AtLeast, "is at least"}, {c.Below, "is below"}, {c.AtMost, "is at most"}} {
			if x.v != nil {
				parts = append(parts, x.word+" "+valueText(*x.v))
			}
		}
		if c.Between != nil {
			parts = append(parts, fmt.Sprintf("is between %s and %s", valueText(c.Between[0]), valueText(c.Between[1])))
		}
		if c.Is != nil {
			parts = append(parts, "is "+valueText(c.Is))
		}
		if c.IsNot != nil {
			parts = append(parts, "is not "+valueText(c.IsNot))
		}
		if c.Changed {
			parts = append(parts, "changed")
		}
		return c.Value + " " + andList(parts)
	case "stale":
		return c.Stale + " has sent nothing for " + human(c.forD)
	case "time":
		return fmt.Sprintf("between %02d:%02d and %02d:%02d", c.from/60, c.from%60, c.to/60, c.to%60)
	case "days":
		return "on " + daysText(c.days, "weekdays")
	case "dates":
		return "from " + dateText(c.Dates.From) + " to " + dateText(c.Dates.To)
	}
	return ""
}

func (s *step) text() string {
	switch {
	case s.Press != "":
		t := "press " + s.Press + " → " + s.Button
		if len(s.Args) > 0 {
			var kv []string
			for k, v := range s.Args {
				kv = append(kv, k+"="+v)
			}
			slices.Sort(kv)
			t += " (" + strings.Join(kv, " ") + ")"
		}
		return t
	case s.Wait != "":
		return "wait " + human(s.wait)
	case s.Incident != nil:
		return "open an incident “" + cmp.Or(s.Incident.Title, "{{.rule}}") + "”"
	case s.Send == "route":
		return "notify through the routes “" + s.Notify + "”"
	case s.Send != "":
		t := "notify " + s.Send + " “" + s.Notify + "”"
		if s.Channels != "" {
			t += " (" + s.Channels + ")"
		}
		return t
	}
	return "notify “" + s.Notify + "”"
}

// ---- checking conditions

// feedData is what the engine knows of a feed it follows.
type feedData struct {
	msg, prev any       // the latest message and the one before
	raw       []byte    // the latest as sent
	seen      time.Time // when the latest came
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

// number reads a number, or a string holding one.
func number(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case string:
		n, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return n, err == nil
	}
	return 0, false
}

// equal compares a value with one from a rule: as numbers when the rule's is one, as text otherwise,
// so "false" and false are the same.
func equal(v, want any) bool {
	if w, ok := want.(float64); ok {
		n, ok := number(v)
		return ok && n == w
	}
	return valueText(v) == valueText(want)
}

// eval says whether the condition holds now. Without live data, values and staleness are unknown,
// which doesn't hold.
func (s *scheduler) eval(c *cond, now time.Time) bool {
	switch c.kind {
	case "all":
		return !slices.ContainsFunc(c.All, func(x *cond) bool { return !s.eval(x, now) })
	case "any":
		return slices.ContainsFunc(c.Any, func(x *cond) bool { return s.eval(x, now) })
	case "not":
		return !s.eval(c.Not, now)
	case "value":
		f := s.data[c.feed]
		if f == nil || f.msg == nil {
			return false
		}
		v, ok := lookup(f.msg, c.path)
		if !ok {
			return false
		}
		if c.Changed {
			if pv, ok := lookup(f.prev, c.path); f.prev == nil || !ok || reflect.DeepEqual(v, pv) {
				return false
			}
		}
		n, isNum := number(v)
		for _, x := range []struct {
			limit *float64
			holds func(n, limit float64) bool
		}{{c.Above, func(n, l float64) bool { return n > l }}, {c.AtLeast, func(n, l float64) bool { return n >= l }},
			{c.Below, func(n, l float64) bool { return n < l }}, {c.AtMost, func(n, l float64) bool { return n <= l }}} {
			if x.limit != nil && (!isNum || !x.holds(n, *x.limit)) {
				return false
			}
		}
		if c.Between != nil && (!isNum || n < c.Between[0] || n > c.Between[1]) {
			return false
		}
		return (c.Is == nil || equal(v, c.Is)) && (c.IsNot == nil || !equal(v, c.IsNot))
	case "stale":
		if !s.live || s.unreadable[c.Stale] != "" {
			return false
		}
		seen := s.started
		if f := s.data[c.Stale]; f != nil && !f.seen.IsZero() {
			seen = f.seen
		}
		return now.Sub(seen) >= c.forD
	case "time":
		lt := now.In(s.loc)
		m := lt.Hour()*60 + lt.Minute()
		if c.from < c.to {
			return m >= c.from && m < c.to
		}
		return m >= c.from || m < c.to
	case "days":
		return c.days[now.In(s.loc).Weekday()]
	case "dates":
		lt := now.In(s.loc)
		d := int(time.Date(lt.Year(), lt.Month(), lt.Day(), 0, 0, 0, 0, time.UTC).Unix() / 86400)
		return d >= c.from && d <= c.to
	}
	return false
}

// checkData says whether a data rule fires now, on a message of its feed (msg) or on the clock.
func (s *scheduler) checkData(r *rule, now time.Time, msg bool) bool {
	if r.If == nil {
		return msg
	}
	if !s.eval(r.If, now) {
		r.met, r.trueSince, r.seen, r.st.Fired = false, time.Time{}, 0, false
		return false
	}
	r.met = true
	if r.trueSince.IsZero() {
		r.trueSince = now
	}
	if msg {
		r.seen++
	}
	switch {
	case now.Sub(r.trueSince) < r.holdFor || r.seen < r.readings:
		return false
	case !r.st.Fired:
		r.st.Fired = true
		return true
	}
	return r.again > 0 && now.Sub(r.st.Last) >= r.again
}

// ---- the engine

type scheduler struct {
	base, token string
	public      string // where people open the server, for links in notices ($UNIDASH_PUBLIC_URL; "" means base)
	loc         *time.Location
	client      *http.Client
	out         io.Writer
	dir         string           // the folder for the control socket; "" for none
	keep        string           // the folder for its saved state ($UNIDASH_STATE, else dir); "" for none
	launch      func(run func()) // starts a run; tests run it at once
	query       func(ctx context.Context, q string, from, to time.Time, step time.Duration) ([]seriesValue, error)
	clock       func() time.Time // now, for notifications; tests set it
	setting     string           // $SETTING_RULES: its SLOs' rules, or rules not moved into the records (schedule_records.go)
	set         atomic.Pointer[alertSet]
	wg          sync.WaitGroup // what it follows live

	mu         sync.Mutex // guards everything below
	ctx        context.Context
	rules      []*rule
	byID       map[string]*rule
	problem    string
	data       map[string]*feedData
	live       bool              // following the feeds
	liveErr    string            // why not
	unreadable map[string]string // feeds it may not read, and why
	started    time.Time
	alive      time.Time // when the engine before this one was last running, from its saved state
	history    []runRecord
	notices    []notice
	box        outbox
	printed    []byte
	recErr     string             // why its records can't be read
	watching   []string           // the feeds it follows
	stopWatch  context.CancelFunc // stops following them
}

type runRecord struct {
	T     time.Time `json:"t"`
	Rule  string    `json:"rule"`
	Name  string    `json:"name"`
	Why   string    `json:"why"`
	OK    bool      `json:"ok"`
	Steps []stepRun `json:"steps,omitempty"`
}

type stepRun struct {
	Step   string `json:"step"`
	OK     bool   `json:"ok"`
	Result string `json:"result,omitempty"`
}

type notice struct {
	T    time.Time `json:"t"`
	Rule string    `json:"rule"`
	Name string    `json:"name"`
	Text string    `json:"text"`
	Tone string    `json:"tone,omitempty"`
}

func newScheduler(base, token, rulesText string, loc *time.Location, out io.Writer) *scheduler {
	s := &scheduler{base: base, token: token, loc: loc, client: &http.Client{Timeout: 70 * time.Second}, out: out,
		launch: func(run func()) { go run() }, ctx: context.Background(), byID: map[string]*rule{}, data: map[string]*feedData{},
		history: []runRecord{}, notices: []notice{}, started: time.Now()}
	s.query, s.clock = s.runQuery, time.Now
	s.public = strings.TrimRight(os.Getenv("UNIDASH_PUBLIC_URL"), "/")
	s.box.init()
	s.setting = rulesText
	rules, al, err := parseSetting(rulesText, loc)
	if err != nil {
		s.problem = err.Error()
	} else {
		s.set.Store(&alertSet{al.routes, al.silences, al.quiet})
		s.problem = strings.Join(al.problems, "; ")
	}
	markFrom(rules, "setting")
	s.rules = rules
	for _, r := range rules {
		if s.byID[r.ID] == nil {
			s.byID[r.ID] = r
		}
	}
	return s
}

func scheduleCmd(args []string) {
	base, token := os.Getenv("UNIDASH_URL"), os.Getenv("UNIDASH_TOKEN")
	if base == "" || token == "" {
		log.Fatal("unidash schedule runs as a server module: it needs UNIDASH_URL and UNIDASH_TOKEN")
	}
	if len(args) > 0 { // an action from the widget, for the running engine
		id := os.Getenv("ARG_RULE")
		if len(args) > 1 {
			id = args[1]
		}
		if a := cmp.Or(os.Getenv("ARG_ALERT"), strings.Join(args[min(2, len(args)):], " ")); args[0] == "incident" && a != "" {
			id += " " + a // which of its alerts
		}
		reply, err := tellEngine(controlDir(token), args[0], id)
		if err != nil {
			fmt.Fprintln(os.Stderr, err) // the widget shows it as it is
			os.Exit(1)
		}
		fmt.Println(reply)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	text := os.Getenv("SETTING_RULES")
	var slo []ruleDef // its SLOs' burn-rate alerts, when its module has no rules setting to bring them
	if json.Unmarshal([]byte(os.Getenv("UNIDASH_SLO_RULES")), &slo) == nil && len(slo) > 0 {
		if t, err := withSLORules(text, slo); err == nil {
			text = t
		}
	}
	s := newScheduler(base, token, text, time.Local, os.Stdout)
	dir := controlDir(token)
	if err := ownDir(dir); err != nil {
		s.problem = strings.TrimSpace(s.problem + " Run now, pause and skip don't work, and nothing is kept when it restarts: " + err.Error())
	} else {
		s.dir, s.keep = dir, dir
	}
	if k := os.Getenv("UNIDASH_STATE"); k != "" && ownDir(k) == nil {
		s.keep = k // the server's folder for this source: what it keeps lasts through server restarts too
	}
	s.run(ctx)
}

// controlDir is the engine's folder, named after its key so that only its own actions find it.
func controlDir(token string) string {
	sum := sha256.Sum256([]byte("unidash schedule " + token))
	return filepath.Join(os.TempDir(), "unidash-schedule-"+hex.EncodeToString(sum[:8]))
}

// ownDir makes the folder, or checks that the one there is this user's and only theirs.
func ownDir(dir string) error {
	os.Mkdir(dir, 0o700)
	return privateDir(dir, 0o077)
}

// privateDir checks that dir is a folder of this user (not a link) that others have none of the access in mask to:
// 0o077 for none at all, 0o022 for a folder nobody else can put a socket in.
func privateDir(dir string, mask os.FileMode) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !fi.IsDir() || fi.Mode().Perm()&mask != 0 || !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s isn't a private folder of this user", dir)
	}
	return nil
}

func (s *scheduler) run(ctx context.Context) {
	s.mu.Lock()
	s.ctx = ctx
	s.mu.Unlock()
	rows, has, err := s.schedRecords(ctx) // its rules, as the widget's forms keep them; the setting's alone without
	if err != nil {
		s.recErr = clip("can't read its rules: "+err.Error(), 300)
	} else if has {
		s.applyRules(schedSetting(rows), true)
	}
	if has || err != nil {
		s.wg.Go(func() { s.followRecords(ctx) })
	}
	s.load()
	if s.dir != "" {
		if err := s.listen(ctx); err != nil {
			s.mu.Lock()
			s.problem = strings.TrimSpace(s.problem + " Run now, pause and skip don't work: " + err.Error())
			s.mu.Unlock()
		}
	}
	now := time.Now()
	s.mu.Lock()
	for _, r := range s.rules {
		if r.sched != nil && r.problem == "" {
			r.next = r.sched.next(now)
		}
	}
	feeds := s.feedsLocked()
	s.mu.Unlock()
	s.followFeeds(ctx, feeds)
	s.report()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	saved := now
	for {
		select {
		case <-ctx.Done():
			s.save()
			s.wg.Wait()
			return
		case now := <-tick.C:
			s.tick(now)
			if now.Sub(saved) > time.Minute { // so the next engine knows when this one stopped
				s.save()
				saved = now
			}
		}
	}
}

type firing struct {
	r   *rule
	why string
	at  time.Time // time rules: when it was due
}

// tick runs what's due: time rules, missed runs to make up, and data rules whose conditions
// changed with the time.
func (s *scheduler) tick(now time.Time) {
	var due []firing
	var queries []*rule
	s.mu.Lock()
	ctx := s.ctx
	for _, r := range s.rules {
		if r.problem != "" || !r.enabled {
			continue
		}
		if r.kind == "query" {
			if !r.querying && !now.Before(r.nextQuery) {
				r.querying = true
				queries = append(queries, r)
			}
			continue
		}
		if r.kind == "data" {
			if s.live && s.checkData(r, now, false) {
				why := r.If.text(true)
				if d := now.Sub(r.trueSince); d >= time.Second {
					why += ", for " + human(d.Round(time.Second))
				}
				due = s.fireData(due, r, why)
			}
			continue
		}
		if !r.caughtUp && (s.live || len(r.feeds) == 0) {
			r.caughtUp = true
			if p := s.missed(r, now); !p.IsZero() {
				due = s.fireTime(due, r, p, now, "making up the run of "+s.when(p)+", missed while the scheduler wasn't running")
			}
		}
		if r.next.IsZero() || now.Before(r.next) {
			continue
		}
		at := r.next
		r.next = r.sched.next(now)
		if now.Sub(at) > max(r.catchUp, time.Minute) { // the computer was asleep, or the clock jumped
			s.addHistory(runRecord{T: now, Rule: r.ID, Name: r.title(), Why: "missed the run of " + s.when(at) + ": the scheduler wasn't running then"})
			continue
		}
		due = s.fireTime(due, r, at, now, "scheduled for "+s.when(at))
	}
	sends := s.outgoing(now)
	s.mu.Unlock()
	for _, r := range queries {
		s.launch(func() { s.checkQuery(ctx, r, now) })
	}
	for _, b := range sends {
		s.launch(func() {
			res, ok := s.deliver(ctx, b.items, b.note)
			why := plural(len(b.items), "notification") + " for " + b.items[0].Dest.Send
			if b.note != "" {
				why += ", " + b.note
			}
			s.mu.Lock()
			s.addHistory(runRecord{T: now, Name: "Notifications", Why: why, OK: ok, Steps: []stepRun{{Step: "send", OK: ok, Result: res}}})
			s.mu.Unlock()
			s.report()
		})
	}
	for _, f := range due {
		if err := s.start(f.r, f.why, false); err != nil && !f.at.IsZero() {
			s.mu.Lock()
			f.r.st.Result = fmt.Sprintf("skipped the run of %s: %v", s.when(f.at), err)
			s.mu.Unlock()
		}
	}
	s.report()
}

// fireTime adds a time rule's run, unless it's paused, skipped or its condition doesn't hold.
func (s *scheduler) fireTime(due []firing, r *rule, at, now time.Time, why string) []firing {
	switch {
	case r.st.Paused:
	case r.st.Skip.Equal(at):
		r.st.Skip = time.Time{}
		r.st.Result, r.st.OK = "skipped the run of "+s.when(at)+", as asked", true
	case r.If != nil && !s.eval(r.If, now):
		r.st.Result, r.st.OK = "skipped the run of "+s.when(at)+": the condition wasn't met", true
	default:
		return append(due, firing{r, why, at})
	}
	return due
}

func (s *scheduler) fireData(due []firing, r *rule, why string) []firing {
	switch {
	case r.st.Paused:
	case r.st.SkipOnce:
		r.st.SkipOnce = false
		r.st.Result, r.st.OK = "skipped once, as asked, at "+s.when(time.Now()), true
	default:
		return append(due, firing{r: r, why: why})
	}
	return due
}

// missed returns a run due while no engine was running, to make up, or zero.
func (s *scheduler) missed(r *rule, now time.Time) time.Time {
	if r.catchUp == 0 || s.alive.IsZero() {
		return time.Time{}
	}
	p := r.sched.last(now, r.catchUp)
	if p.IsZero() || !p.After(s.alive) || !p.After(r.st.Last) || r.st.Skip.Equal(p) {
		return time.Time{}
	}
	return p
}

func (s *scheduler) when(t time.Time) string { return t.In(s.loc).Format("Mon 2 Jan 15:04") }

// receive takes a message of a feed. A message from what the feed kept (onlyNew) counts only if
// it isn't the one seen last.
func (s *scheduler) receive(feed string, raw []byte, seen time.Time, onlyNew bool) {
	var msg any
	if json.Unmarshal(raw, &msg) != nil {
		return
	}
	now := time.Now()
	var due []firing
	s.mu.Lock()
	f := s.data[feed]
	if f == nil {
		f = &feedData{}
		s.data[feed] = f
	}
	if onlyNew && bytes.Equal(f.raw, raw) {
		f.seen = seen
		s.mu.Unlock()
		return
	}
	f.prev, f.msg, f.raw, f.seen = f.msg, msg, slices.Clone(raw), seen
	for _, r := range s.rules {
		if r.kind == "data" && r.When.Data == feed && r.problem == "" && r.enabled && s.checkData(r, now, true) {
			why := feed + " sent data"
			if r.If != nil {
				why = r.If.text(true)
			}
			due = s.fireData(due, r, why)
		}
	}
	s.mu.Unlock()
	for _, x := range due {
		s.start(x.r, x.why, false)
	}
	s.report()
}

// start runs a rule now, unless it's running, cooling down (unless forced) or ran too often. A
// query rule runs its actions once for each alert in evs; alerts that come while it runs wait.
func (s *scheduler) start(r *rule, why string, force bool, evs ...alertEvent) error {
	now := time.Now()
	s.mu.Lock()
	r.recent = slices.DeleteFunc(r.recent, func(t time.Time) bool { return now.Sub(t) >= time.Minute })
	var err error
	switch {
	case r.running && len(evs) > 0:
		r.queued = append(r.queued, evs...)
		r.queued = r.queued[max(0, len(r.queued)-100):]
		s.mu.Unlock()
		return nil
	case r.running:
		err = errors.New("it was still running")
	case !force && r.cooldown > 0 && !r.st.Last.IsZero() && now.Sub(r.st.Last) < r.cooldown:
		err = fmt.Errorf("it ran less than %s before", human(r.cooldown))
	case len(r.recent) >= maxRunsPerMinute:
		err = fmt.Errorf("it started %d times in a minute: held back for now, in case it's looping", maxRunsPerMinute)
		if now.Sub(r.held) >= time.Minute {
			r.held = now
			s.addHistory(runRecord{T: now, Rule: r.ID, Name: r.title(), Why: why, Steps: []stepRun{{Step: "held back", Result: err.Error()}}})
		}
	}
	if err == nil {
		r.running, r.recent = true, append(r.recent, now)
		r.st.Last, r.st.Result, r.st.OK = now, "running", true
	}
	ctx := s.ctx
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.report()
	if len(evs) == 0 {
		evs = []alertEvent{{why: why, vars: r.vars()}}
	}
	s.launch(func() { s.execute(ctx, r, now, evs) })
	return nil
}

// execute does a rule's actions for each alert, then for those that came meanwhile.
func (s *scheduler) execute(ctx context.Context, r *rule, started time.Time, evs []alertEvent) {
	var rec runRecord
	for {
		for _, ev := range evs {
			rec = s.runSteps(ctx, r, ev, started)
			started = time.Now()
			s.mu.Lock()
			s.addHistory(rec)
			s.mu.Unlock()
		}
		s.mu.Lock()
		if evs, r.queued = r.queued, nil; len(evs) == 0 {
			r.running, r.st.OK, r.st.Result = false, rec.OK, clip(resultOf(rec), 500)
			s.mu.Unlock()
			break
		}
		s.mu.Unlock()
		s.report()
	}
	s.report()
}

// runSteps does a rule's actions in order, stopping at one that fails.
func (s *scheduler) runSteps(ctx context.Context, r *rule, ev alertEvent, started time.Time) runRecord {
	rec := runRecord{T: started, Rule: r.ID, Name: r.title(), Why: ev.why, OK: true}
	for _, st := range r.Do {
		res := stepRun{Step: st.text(), OK: true}
		switch {
		case st.Press != "":
			res.Result, res.OK = s.press(ctx, st, ev.vars)
		case st.Wait != "":
			select {
			case <-ctx.Done():
				res.Result, res.OK = "the scheduler stopped", false
			case <-time.After(st.wait):
			}
		case st.Incident != nil:
			res.Result, res.OK = s.incident(ctx, r, st, ev.vars)
		default:
			res.Result, res.OK = s.notify(ctx, r, st, ev.vars)
		}
		rec.Steps = append(rec.Steps, res)
		if !res.OK {
			rec.OK = false
			break
		}
	}
	return rec
}

// resultOf is what a run says: what its last step that said something said, or why it failed.
func resultOf(rec runRecord) string {
	last := rec.Steps[len(rec.Steps)-1]
	if !rec.OK {
		return last.Step + ": " + last.Result
	}
	result := "done"
	for _, st := range rec.Steps {
		if st.Result != "" {
			result = st.Result
		}
	}
	return result
}

// notify shows a notice in the widget, or sends it through a notify source's send action, or
// through the routes that match it. A silence keeps it in.
func (s *scheduler) notify(ctx context.Context, r *rule, st step, vars map[string]any) (string, bool) {
	text, err := st.render("notify", st.Notify, vars)
	if err != nil {
		return err.Error(), false
	}
	now := s.clock()
	series, _ := vars["labels"].(map[string]string)
	it := outItem{Rule: r.ID, Labels: alertLabels(r.ID, series, severityOf(st.Tone)), Text: text, Severity: severityOf(st.Tone)}
	if id := s.silencedBy(it.Labels, now); id != "" {
		return "silenced by " + id, true
	}
	if st.Send == "" {
		s.mu.Lock()
		s.notices = append([]notice{{T: now, Rule: r.ID, Name: r.title(), Text: text, Tone: st.Tone}}, s.notices...)
		s.notices = s.notices[:min(len(s.notices), keepNotices)]
		s.mu.Unlock()
		return "", true
	}
	if it.Title, err = st.render("title", cmp.Or(st.Title, r.title()), vars); err != nil {
		return err.Error(), false
	}
	if r.kind == "query" {
		it.State, it.Key = vars["state"].(string), labelsText(series)
		if vars["noData"] == true {
			it.Key = noDataKey
		}
		if link := cmp.Or(s.public, s.base) + "/explore?q=" + url.QueryEscape(r.When.Query); len(link) <= 1024 {
			it.Link = link
		}
	}
	if st.Send != "route" {
		it.Dest = dest{Send: st.Send, Channels: st.Channels}
		return s.deliver(ctx, []outItem{it}, "")
	}
	var out []string
	ok, matched := true, false
	for _, rt := range s.alerting().routes {
		if !matchAll(rt.match, it.Labels) {
			continue
		}
		res, sent := s.route(ctx, rt.dest, it, vars["again"] == true, now)
		out, ok, matched = append(out, res), ok && sent, true
		if !rt.Continue {
			break
		}
	}
	if !matched {
		return "no route matches " + labelsText(it.Labels), false
	}
	return strings.Join(out, "; "), ok
}

// incident opens an incident through the API, or joins this alert to the open one it's in; its later firings join
// it by themselves. A resolution opens nothing: people close incidents.
func (s *scheduler) incident(ctx context.Context, r *rule, st step, vars map[string]any) (string, bool) {
	if vars["state"] == "resolved" {
		return "resolved: the incident stays open until someone resolves it", true
	}
	title, err := st.render("title", cmp.Or(st.Incident.Title, r.title()), vars)
	if err != nil {
		return err.Error(), false
	}
	body, _ := json.Marshal(map[string]any{"title": title, "severity": st.Incident.Severity, "page": st.Incident.Page,
		"alert": map[string]any{"rule": r.ID, "name": r.title(), "labels": vars["labels"], "value": vars["value"], "state": cmp.Or(vars["state"], any("firing"))}})
	req, _ := http.NewRequestWithContext(ctx, "POST", s.base+"/api/incidents", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return clip("failed: "+err.Error(), 500), false
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	var out struct {
		ID     int
		Joined bool
	}
	if resp.StatusCode >= 400 || json.Unmarshal(b, &out) != nil {
		return clip(fmt.Sprintf("failed: %s: %s", resp.Status, strings.TrimSpace(string(b))), 500), false
	}
	if out.Joined {
		return fmt.Sprintf("joined incident %d", out.ID), true
	}
	return fmt.Sprintf("opened incident %d", out.ID), true
}

func (s *scheduler) addHistory(rec runRecord) {
	s.history = append([]runRecord{rec}, s.history...)
	s.history = s.history[:min(len(s.history), keepHistory)]
}

// press presses a button through the API, trying again after a failure as often as the step says.
func (s *scheduler) press(ctx context.Context, st step, vars map[string]any) (string, bool) {
	src, name, _ := strings.Cut(st.Press, "/")
	args := st.Args
	if vars != nil && st.tmpl != nil {
		args = map[string]string{}
		for k, v := range st.Args {
			var err error
			if args[k], err = st.render("args."+k, v, vars); err != nil {
				return err.Error(), false
			}
		}
	}
	body, _ := json.Marshal(map[string]any{"args": args})
	var err error
	for try := 0; ; try++ {
		req, _ := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("%s/api/feeds/%s/%s/actions/%s", s.base, src, name, st.Button), bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+s.token)
		req.Header.Set("Content-Type", "application/json")
		var resp *http.Response
		if resp, err = s.client.Do(req); err == nil {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
			resp.Body.Close()
			out := strings.TrimSpace(string(b))
			if resp.StatusCode < 400 {
				result := "pressed " + st.Button
				if out != "" {
					result += ": " + out
				}
				return clip(result, 500), true
			}
			err = fmt.Errorf("%s: %s", resp.Status, out)
		}
		if try >= st.Retry || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
	log.Printf("scheduler: press %s %s: %v", st.Press, st.Button, err)
	msg := "failed: " + err.Error()
	if st.Retry > 0 {
		msg = fmt.Sprintf("failed %s: %v", plural(st.Retry+1, "time"), err)
	}
	return clip(msg, 500), false
}

// ---- query rules

// seriesValue is a series of a query's result: its labels and its last value.
type seriesValue struct {
	labels map[string]string
	value  float64
}

// alertEvent is one run of a rule's actions: why it runs, and what its templates can use.
type alertEvent struct {
	why  string
	vars map[string]any
}

// vars is what a rule's templates can use when no alert in particular runs it.
func (r *rule) vars() map[string]any {
	return map[string]any{"labels": map[string]string{}, "value": 0.0, "rule": r.title(), "state": "", "query": r.When.Query, "noData": false, "again": false}
}

// checkQuery runs a query rule's query, moves its alerts on, and runs its actions for those that
// started firing, fire again or were resolved. A query that fails is tried again next time.
func (s *scheduler) checkQuery(ctx context.Context, r *rule, now time.Time) {
	window := (5*time.Minute + r.queryEvery - 1) / r.queryEvery * r.queryEvery // 5 minutes or more, so a step ends now
	series, err := s.query(ctx, r.When.Query, now.Add(-window), now, r.queryEvery)
	var run []alertEvent
	s.mu.Lock()
	r.querying, r.nextQuery = false, now.Add(r.queryEvery)
	if err != nil {
		r.queryErr = clip("the query failed: "+err.Error(), 300)
	} else {
		r.queryErr = ""
		skip := r.st.SkipOnce
		for _, ev := range s.moveAlerts(r, series, now) {
			note := ""
			switch {
			case ev.vars["state"] == "resolved" && !r.When.Resolved:
			case r.st.Paused:
				note = ", while paused"
			case r.If != nil && !s.eval(r.If, now):
				note = ", but the condition wasn't met"
			case skip:
				note, r.st.SkipOnce = ", skipped once, as asked", false
			default:
				run = append(run, ev)
				continue
			}
			s.addHistory(runRecord{T: now, Rule: r.ID, Name: r.title(), Why: ev.why + note})
		}
	}
	s.mu.Unlock()
	if len(run) > 0 {
		if err := s.start(r, run[0].why, false, run...); err != nil {
			s.mu.Lock()
			for _, ev := range run {
				s.addHistory(runRecord{T: now, Rule: r.ID, Name: r.title(), Why: ev.why + ", not run: " + err.Error()})
			}
			r.st.Result = "not run: " + err.Error()
			s.mu.Unlock()
		}
	}
	s.report()
}

const noDataKey = "no data"

// moveAlerts takes a query's series: each is pending while it holds, firing once it held for
// "for", and resolved when it stops holding or goes away. It returns what to tell.
func (s *scheduler) moveAlerts(r *rule, series []seriesValue, now time.Time) (evs []alertEvent) {
	if r.st.Alerts == nil || r.st.AlertQuery != r.When.Query { // kept from before the rule changed
		r.st.Alerts, r.st.AlertQuery = map[string]*alert{}, r.When.Query
	}
	seen := map[string]bool{}
	move := func(key string, labels map[string]string, holds bool, value float64, hold time.Duration, noData bool) {
		seen[key] = true
		a := r.st.Alerts[key]
		switch {
		case !holds && a != nil && a.State == "pending":
			delete(r.st.Alerts, key)
		case !holds && a != nil && a.State == "firing":
			a.State, a.Since, a.Value = "resolved", now, value
			evs = append(evs, s.alertEvent(r, a, "resolved"))
		case !holds:
		default:
			if a == nil || a.State == "resolved" {
				a = &alert{Labels: labels, State: "pending", Since: now, NoData: noData}
				r.st.Alerts[key] = a
			}
			a.Value = value
			if a.State == "pending" && now.Sub(a.Since) >= hold {
				a.State, a.Since, a.Sent = "firing", now, now
				evs = append(evs, s.alertEvent(r, a, "firing"))
			} else if a.State == "firing" && r.again > 0 && now.Sub(a.Sent) >= r.again {
				a.Sent = now
				evs = append(evs, s.alertEvent(r, a, "still firing"))
			}
		}
	}
	if r.When.Op != "" {
		for _, x := range series {
			move(labelsText(x.labels), x.labels, compare(x.value, r.When.Op, *r.When.Value), x.value, r.holdFor, false)
		}
	}
	if r.noData > 0 {
		move(noDataKey, map[string]string{}, len(series) == 0, 0, r.noData, true)
	}
	for _, key := range slices.Sorted(maps.Keys(r.st.Alerts)) {
		switch a := r.st.Alerts[key]; {
		case a.State == "resolved" && now.Sub(a.Since) > time.Hour:
			delete(r.st.Alerts, key)
		case !seen[key]: // the series went away
			move(key, a.Labels, false, a.Value, 0, a.NoData)
		}
	}
	return evs
}

// alertEvent is a run of a rule's actions for one alert; word is firing, still firing or resolved.
func (s *scheduler) alertEvent(r *rule, a *alert, word string) alertEvent {
	vars := r.vars()
	vars["labels"], vars["value"], vars["state"], vars["noData"], vars["again"] = a.Labels, a.Value, a.State, a.NoData, word == "still firing"
	what := labelsText(a.Labels) + " = " + strconv.FormatFloat(a.Value, 'g', 4, 64)
	switch {
	case a.NoData && a.State == "firing":
		what = "no data for " + human(r.noData)
	case a.NoData:
		what = "data again"
	}
	return alertEvent{why: word + ": " + what, vars: vars}
}

func compare(v float64, op string, x float64) bool {
	switch op {
	case ">":
		return v > x
	case ">=":
		return v >= x
	case "<":
		return v < x
	case "<=":
		return v <= x
	case "==":
		return v == x
	}
	return v != x
}

// labelsText is a series' labels the way LogQL writes them: {unit="ssh.service"}.
func labelsText(l map[string]string) string {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(l)) {
		parts = append(parts, k+"="+strconv.Quote(l[k]))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// runQuery runs a metric query through the API and returns each series' last value.
func (s *scheduler) runQuery(ctx context.Context, q string, from, to time.Time, step time.Duration) ([]seriesValue, error) {
	var res struct {
		Kind   string
		Value  *float64
		Series []struct {
			Labels map[string]string
			Points []struct{ V float64 }
		}
	}
	path := fmt.Sprintf("/api/query?q=%s&from=%d&to=%d&step=%s", url.QueryEscape(q), from.UnixNano(), to.UnixNano(), strconv.FormatFloat(step.Seconds(), 'f', -1, 64))
	if _, err := s.get(ctx, path, &res); err != nil {
		return nil, err
	}
	var out []seriesValue
	switch res.Kind {
	case "scalar":
		if res.Value != nil {
			out = append(out, seriesValue{map[string]string{}, *res.Value})
		}
	case "series":
		for _, x := range res.Series {
			if x.Labels == nil {
				x.Labels = map[string]string{}
			}
			if n := len(x.Points); n > 0 {
				out = append(out, seriesValue{x.Labels, x.Points[n-1].V})
			}
		}
	default:
		return nil, errors.New("it gives lines, not numbers: count them, like count_over_time({…}[5m]) or rate({…}[5m])")
	}
	return out, nil
}

// ---- routes, groups, repeats, silences and quiet hours

// alerting is how notifications go out, from the rules setting.
type alerting struct {
	routes   []*route
	silences []*silence
	quiet    []*quiet
	problems []string
}

// matcher is one label test, as in LogQL: "critical" or "=critical", "!=info", "=~nginx.*", "!~test-.*".
type matcher struct {
	label, op, value string
	re               *regexp.Regexp
}

var matchLabelRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

func parseMatchers(m map[string]string) ([]matcher, error) {
	var out []matcher
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !matchLabelRe.MatchString(k) {
			return nil, fmt.Errorf("%q isn't a label name", k)
		}
		mt := matcher{label: k, op: "=", value: m[k]}
		for _, op := range []string{"=~", "!~", "!=", "="} {
			if v, ok := strings.CutPrefix(m[k], op); ok {
				mt.op, mt.value = op, v
				break
			}
		}
		if mt.op == "=~" || mt.op == "!~" {
			re, err := regexp.Compile("^(?:" + mt.value + ")$")
			if err != nil {
				return nil, fmt.Errorf("%s: %q isn't a regular expression", k, mt.value)
			}
			mt.re = re
		}
		out = append(out, mt)
	}
	return out, nil
}

// matchAll says whether labels pass every matcher; a missing label is empty.
func matchAll(ms []matcher, labels map[string]string) bool {
	for _, m := range ms {
		v := labels[m.label]
		var ok bool
		switch m.op {
		case "=":
			ok = v == m.value
		case "!=":
			ok = v != m.value
		case "=~":
			ok = m.re.MatchString(v)
		default:
			ok = !m.re.MatchString(v)
		}
		if !ok {
			return false
		}
	}
	return true
}

// route sends the notifications that match it (and reach it) to a notify source.
type route struct {
	Match         map[string]string `json:"match,omitempty"`
	Send          string            `json:"send,omitempty"`
	Chain         string            `json:"chain,omitempty"` // or pages this escalation chain (oncall.go)
	Channels      string            `json:"channels,omitempty"`
	Continue      bool              `json:"continue,omitempty"`
	GroupBy       []string          `json:"groupBy,omitempty"`
	GroupWait     string            `json:"groupWait,omitempty"`
	GroupInterval string            `json:"groupInterval,omitempty"`
	Repeat        string            `json:"repeat,omitempty"`
	match         []matcher
	dest          dest
}

// dest is where a notification goes, and how its route groups and repeats it.
type dest struct {
	Send     string        `json:"send"`
	Channels string        `json:"channels,omitempty"`
	Group    bool          `json:"group,omitempty"`
	GroupBy  []string      `json:"groupBy,omitempty"`
	Wait     time.Duration `json:"wait,omitempty"`
	Interval time.Duration `json:"interval,omitempty"`
	Repeat   time.Duration `json:"repeat,omitempty"`
}

func (rt *route) check(*time.Location) error {
	var err error
	if rt.match, err = parseMatchers(rt.Match); err != nil {
		return fmt.Errorf("match: %v", err)
	}
	send := rt.Send
	switch {
	case rt.Chain != "" && rt.Send != "":
		return errors.New("a route sends to a notify source or pages an escalation chain, not both")
	case rt.Chain != "" && !nameRe.MatchString(rt.Chain):
		return errors.New(`chain is an escalation chain's name, like "platform"`)
	case rt.Chain != "":
		send = "chain:" + rt.Chain // deliver pages it; groups and repeats keep it apart from notify sources
	case !buttonRe.MatchString(rt.Send):
		return errors.New(`send is a server source of the notify module, like "server/alerts"`)
	}
	if rt.Channels != "" && (len(rt.Channels) > 200 || !channelsRe.MatchString(rt.Channels)) {
		return errors.New(`channels are names with commas between them, like "phone,mail"`)
	}
	for _, k := range rt.GroupBy {
		if !matchLabelRe.MatchString(k) {
			return fmt.Errorf("groupBy: %q isn't a label name", k)
		}
	}
	d := dest{Send: send, Channels: rt.Channels, GroupBy: rt.GroupBy, Group: rt.GroupBy != nil || rt.GroupWait != "", Wait: 30 * time.Second, Interval: 5 * time.Minute}
	if !d.Group && rt.GroupInterval != "" {
		return errors.New("groupInterval goes with groupBy or groupWait")
	}
	for _, x := range []struct {
		s, name string
		d       *time.Duration
	}{{rt.GroupWait, "groupWait", &d.Wait}, {rt.GroupInterval, "groupInterval", &d.Interval}, {rt.Repeat, "repeat", &d.Repeat}} {
		if x.s != "" {
			if *x.d, err = optDuration(x.s, x.name); err != nil {
				return err
			}
		}
	}
	rt.dest = d
	return nil
}

// silence keeps matching notifications from going out until a time; their alerts still move on.
type silence struct {
	ID      string            `json:"id"`
	Match   map[string]string `json:"match"`
	Until   string            `json:"until"`
	Comment string            `json:"comment,omitempty"`
	By      string            `json:"by,omitempty"`
	match   []matcher
	until   time.Time
}

func (sl *silence) check(loc *time.Location) error {
	if !idRuleRe.MatchString(sl.ID) {
		return fmt.Errorf("bad id %q: use letters, digits, - and _", sl.ID)
	}
	if len(sl.Match) == 0 {
		return errors.New("match needs a label, or it would silence everything")
	}
	var err error
	if sl.match, err = parseMatchers(sl.Match); err != nil {
		return fmt.Errorf("match: %v", err)
	}
	t, hasTime, err := whenOf(sl.Until, loc)
	if err != nil {
		return fmt.Errorf("until: %v", err)
	}
	if !hasTime {
		t = endOfDay(t, loc)
	}
	sl.until = t
	if len(sl.Comment) > 300 || len(sl.By) > 100 {
		return errors.New("the comment is at most 300 characters, by at most 100")
	}
	return nil
}

// quiet is a time of day (on some days) when notifications wait, unless they match except.
type quiet struct {
	From   string            `json:"from"`
	To     string            `json:"to"`
	Days   []string          `json:"days,omitempty"`
	Except map[string]string `json:"except,omitempty"`
	from   int               // minutes of the day
	to     int
	days   [7]bool // the days it starts on
	except []matcher
	loc    *time.Location
}

func (q *quiet) check(loc *time.Location) error {
	a, err1 := clockOf(q.From)
	b, err2 := clockOf(q.To)
	if err1 != nil || err2 != nil || a == b {
		return errors.New(`quiet hours need from and to, like "22:00" and "07:00"`)
	}
	q.from, q.to, q.loc = a.h*60+a.m, b.h*60+b.m, loc
	var err error
	if q.days, err = weekdaySet(q.Days); err != nil {
		return err
	}
	if len(q.Days) == 0 {
		q.days = [7]bool{true, true, true, true, true, true, true}
	}
	if q.except, err = parseMatchers(q.Except); err != nil {
		return fmt.Errorf("except: %v", err)
	}
	return nil
}

// active says whether t is in the quiet hours; past midnight, they belong to the day they started.
func (q *quiet) active(t time.Time) bool {
	lt := t.In(q.loc)
	m, day := lt.Hour()*60+lt.Minute(), lt.Weekday()
	if q.from < q.to {
		return q.days[day] && m >= q.from && m < q.to
	}
	return q.days[day] && m >= q.from || q.days[(day+6)%7] && m < q.to
}

// outItem is one notification on its way out.
type outItem struct {
	Dest     dest              `json:"dest"`
	Rule     string            `json:"rule"`
	Key      string            `json:"key,omitempty"`   // the alert's, when it's one
	State    string            `json:"state,omitempty"` // firing or resolved
	Labels   map[string]string `json:"labels"`          // with rule and severity
	Title    string            `json:"title"`
	Text     string            `json:"text"`
	Severity string            `json:"severity"`
	Link     string            `json:"link,omitempty"`
	Sent     time.Time         `json:"sent,omitzero"` // repeats: when it last went out
}

// outbox is what waits to go out: alerts gathering in groups, what quiet hours hold, and the
// alerts routes repeat while they fire. It's kept with the engine's state.
type outbox struct {
	Groups  map[string]*group   `json:"groups,omitempty"`
	Held    []outItem           `json:"held,omitempty"`
	Repeats map[string]*outItem `json:"repeats,omitempty"`
}

type group struct {
	Items    []outItem     `json:"items,omitempty"`
	Due      time.Time     `json:"due,omitzero"`  // when the items go out
	Last     time.Time     `json:"last,omitzero"` // when it last sent
	Interval time.Duration `json:"interval"`
}

func (o *outbox) init() {
	if o.Groups == nil {
		o.Groups = map[string]*group{}
	}
	if o.Repeats == nil {
		o.Repeats = map[string]*outItem{}
	}
}

func severityOf(tone string) string {
	return cmp.Or(map[string]string{"bad": "critical", "warn": "warning"}[tone], "info")
}

// alertLabels are what routes, silences and quiet hours match: the series' labels, the rule's id
// and the notification's severity.
func alertLabels(rule string, series map[string]string, severity string) map[string]string {
	l := maps.Clone(series)
	if l == nil {
		l = map[string]string{}
	}
	l["rule"], l["severity"] = rule, severity
	return l
}

// silencedBy returns the silence that keeps a notification with these labels in, or "".
func (s *scheduler) silencedBy(labels map[string]string, now time.Time) string {
	for _, sl := range s.alerting().silences {
		if now.Before(sl.until) && matchAll(sl.match, labels) {
			return sl.ID
		}
	}
	return ""
}

// quietFor says whether quiet hours hold a notification with these labels now.
func (s *scheduler) quietFor(labels map[string]string, now time.Time) bool {
	return slices.ContainsFunc(s.alerting().quiet, func(q *quiet) bool {
		return q.active(now) && (len(q.except) == 0 || !matchAll(q.except, labels))
	})
}

// route takes a notification through a route: repeated while it fires, grouped, or sent now.
// An alert's "again" doesn't go through a route that repeats it itself.
func (s *scheduler) route(ctx context.Context, d dest, it outItem, again bool, now time.Time) (string, bool) {
	it.Dest = d
	if d.Repeat > 0 && it.Key != "" {
		if again {
			return "its route repeats it every " + human(d.Repeat), true
		}
		k := d.Send + "|" + d.Channels + "|" + it.Rule + "|" + it.Key
		s.mu.Lock()
		if it.State == "firing" {
			c := it
			c.Sent = now
			s.box.Repeats[k] = &c
		} else {
			delete(s.box.Repeats, k)
		}
		s.mu.Unlock()
	}
	if d.Group {
		s.mu.Lock()
		s.enqueue(it, now)
		s.mu.Unlock()
		return "grouped for " + d.Send, true
	}
	return s.deliver(ctx, []outItem{it}, "")
}

// enqueue adds a notification to its group: a new group goes out after its wait, one that sent
// lately after its interval. The same alert again takes its earlier place.
func (s *scheduler) enqueue(it outItem, now time.Time) {
	by := map[string]string{}
	for _, k := range it.Dest.GroupBy {
		by[k] = it.Labels[k]
	}
	key := it.Dest.Send + "|" + it.Dest.Channels + "|" + labelsText(by)
	g := s.box.Groups[key]
	if g == nil {
		g = &group{}
		s.box.Groups[key] = g
	}
	g.Interval = it.Dest.Interval
	if len(g.Items) == 0 {
		g.Due = now.Add(it.Dest.Wait)
		if !g.Last.IsZero() && now.Sub(g.Last) < g.Interval {
			g.Due = g.Last.Add(g.Interval)
		}
	}
	g.Items = append(slices.DeleteFunc(g.Items, func(x outItem) bool { return it.Key != "" && x.Rule == it.Rule && x.Key == it.Key }), it)
	g.Items = g.Items[max(0, len(g.Items)-200):]
}

// hold keeps a notification for the end of quiet hours. An alert resolved while its firing waits
// takes both out: neither goes out.
func (s *scheduler) hold(it outItem) {
	n := len(s.box.Held)
	s.box.Held = slices.DeleteFunc(s.box.Held, func(h outItem) bool {
		return it.Key != "" && h.Key == it.Key && h.Rule == it.Rule && h.Dest.Send == it.Dest.Send && h.Dest.Channels == it.Dest.Channels
	})
	if it.State == "resolved" && len(s.box.Held) < n {
		return
	}
	s.box.Held = append(s.box.Held, it)
	s.box.Held = s.box.Held[max(0, len(s.box.Held)-500):]
}

// deliver sends notifications for one source as one, except those quiet hours hold.
func (s *scheduler) deliver(ctx context.Context, items []outItem, note string) (string, bool) {
	if chain, ok := strings.CutPrefix(items[0].Dest.Send, "chain:"); ok {
		return s.pageChain(ctx, chain, items) // who's on call is awake: quiet hours don't hold pages
	}
	now := s.clock()
	var send []outItem
	s.mu.Lock()
	for _, it := range items {
		if s.quietFor(it.Labels, now) {
			s.hold(it)
		} else {
			send = append(send, it)
		}
	}
	s.mu.Unlock()
	if len(send) == 0 {
		return "held for the end of quiet hours", true
	}
	d := send[0].Dest
	args := combine(send, note)
	if d.Channels != "" {
		args["channels"] = d.Channels
	}
	res, ok := s.press(ctx, step{Press: d.Send, Button: "send", Args: args}, nil)
	return strings.Replace(res, "pressed send", "sent to "+d.Send, 1), ok
}

// pageChain pages an escalation chain (oncall.go) for each notification, or resolves the page of an alert that's
// over. An alert's page has the rule and the alert's labels as its key, so the same alert again joins its open page.
func (s *scheduler) pageChain(ctx context.Context, chain string, items []outItem) (string, bool) {
	var out []string
	ok := true
	for _, it := range items {
		body, _ := json.Marshal(map[string]string{"title": it.Title, "text": it.Text, "severity": it.Severity, "link": it.Link,
			"key": it.Rule + "|" + it.Key, "state": it.State})
		req, _ := http.NewRequestWithContext(ctx, "POST", s.base+"/api/oncall/chains/"+chain+"/page", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+s.token)
		req.Header.Set("Content-Type", "application/json")
		res, err := s.client.Do(req)
		if err == nil {
			b, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
			res.Body.Close()
			if res.StatusCode >= 400 {
				err = fmt.Errorf("%s: %s", res.Status, strings.TrimSpace(string(b)))
			}
		}
		switch {
		case err != nil:
			out, ok = append(out, "failed: "+err.Error()), false
		case it.State == "resolved":
			out = append(out, "resolved its page")
		default:
			out = append(out, "paged "+chain)
		}
	}
	return clip(strings.Join(out, "; "), 500), ok
}

// combine makes notifications one: "3 alerts: <their titles>", their texts one after the other,
// the highest severity.
func combine(items []outItem, note string) map[string]string {
	rank := map[string]int{"info": 0, "warning": 1, "critical": 2}
	var titles, texts []string
	severity, link := "info", ""
	for _, it := range items {
		if !slices.Contains(titles, it.Title) {
			titles = append(titles, it.Title)
		}
		text := it.Text
		if it.State == "resolved" && len(items) > 1 {
			text = "resolved: " + text
		}
		texts = append(texts, text)
		if rank[it.Severity] > rank[severity] {
			severity = it.Severity
		}
		link = cmp.Or(link, it.Link)
	}
	title := items[0].Title
	if len(items) > 1 {
		title = fmt.Sprintf("%d alerts: %s", len(items), strings.Join(titles, ", "))
	}
	if note != "" {
		title += " (" + note + ")"
	}
	args := map[string]string{"title": clip(title, 1024), "text": clip(strings.Join(texts, "\n"), 4096), "severity": severity}
	if link != "" {
		args["link"] = link
	}
	return args
}

type batch struct {
	items []outItem
	note  string
}

// outgoing takes what's due to go out: alerts routes repeat, groups whose time came, and what
// quiet hours held, once they're over.
func (s *scheduler) outgoing(now time.Time) (out []batch) {
	for _, k := range slices.Sorted(maps.Keys(s.box.Repeats)) {
		it := s.box.Repeats[k]
		r := s.byID[it.Rule]
		switch {
		case r == nil || r.st.Alerts[it.Key] == nil || r.st.Alerts[it.Key].State != "firing":
			delete(s.box.Repeats, k)
		case now.Sub(it.Sent) >= it.Dest.Repeat:
			it.Sent = now
			if it.Dest.Group {
				s.enqueue(*it, now)
			} else {
				out = append(out, batch{[]outItem{*it}, "still firing"})
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(s.box.Groups)) {
		switch g := s.box.Groups[k]; {
		case len(g.Items) > 0 && !now.Before(g.Due):
			out = append(out, batch{items: g.Items})
			g.Items, g.Last = nil, now
		case len(g.Items) == 0 && now.Sub(g.Last) >= g.Interval:
			delete(s.box.Groups, k)
		}
	}
	var still []outItem
	byDest := map[string][]outItem{}
	var order []string
	for _, it := range s.box.Held {
		if s.quietFor(it.Labels, now) {
			still = append(still, it)
			continue
		}
		k := it.Dest.Send + "|" + it.Dest.Channels
		if byDest[k] == nil {
			order = append(order, k)
		}
		byDest[k] = append(byDest[k], it)
	}
	s.box.Held = still
	for _, k := range order {
		out = append(out, batch{byDest[k], "held during quiet hours"})
	}
	return out
}

// ---- following feeds

// watch follows the feeds that rules read, reconnecting when the connection drops.
func (s *scheduler) watch(ctx context.Context, feeds []string) {
	delay := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := s.follow(ctx, feeds)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			delay = time.Second
		}
		log.Printf("scheduler: live data: %v (again in %s)", err, delay)
		s.setLive(false, "can't follow its feeds: "+err.Error())
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
		delay = min(2*delay, 30*time.Second)
	}
}

func (s *scheduler) follow(ctx context.Context, feeds []string) error {
	// A feed it may not read, like a source removed since, would make the whole stream fail: only
	// the rules that read it wait. shortcut: such a feed is looked at again only when the stream
	// reconnects or the rules are saved.
	var list []struct{ ID string }
	if _, err := s.get(ctx, "/api/feeds", &list); err != nil {
		return err
	}
	var readable []string
	unreadable := map[string]string{}
	for _, f := range feeds {
		if slices.ContainsFunc(list, func(x struct{ ID string }) bool { return x.ID == f }) {
			readable = append(readable, f)
		} else {
			unreadable[f] = f + " isn't a feed it may read: it was removed, or Runs as may not see it"
		}
	}
	s.mu.Lock()
	s.unreadable = unreadable
	s.mu.Unlock()
	if len(readable) == 0 {
		return errors.New("it may read none of the feeds its rules need")
	}
	// What each feed kept: how old its latest message is, and what the stream sends again first.
	replay, left := map[string]map[string]bool{}, map[string]int{}
	for _, f := range readable {
		var kept struct {
			Age  *float64
			Data []json.RawMessage
		}
		if code, err := s.get(ctx, "/api/feeds/"+f, &kept); err != nil && code != http.StatusNotFound { // 404: nothing yet
			return fmt.Errorf("%s: %v", f, err)
		}
		replay[f], left[f] = map[string]bool{}, len(kept.Data)
		for _, d := range kept.Data {
			replay[f][string(d)] = true
		}
		if n := len(kept.Data); n > 0 {
			seen := time.Now()
			if kept.Age != nil {
				seen = seen.Add(-time.Duration(*kept.Age * float64(time.Second)))
			}
			s.receive(f, kept.Data[n-1], seen, true)
		}
	}
	u := s.base + "/api/stream?feeds=" + url.QueryEscape(strings.Join(readable, ","))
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
	s.setLive(true, "")
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 80<<20)
	for sc.Scan() {
		var ev struct {
			F string          `json:"f"`
			D json.RawMessage `json:"d"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.D == nil {
			continue // heartbeats and status lines
		}
		if left[ev.F] > 0 && replay[ev.F][string(ev.D)] {
			left[ev.F]--
			continue // sent again on connecting
		}
		left[ev.F] = 0 // from here on, everything is new, even a message like one before
		s.receive(ev.F, ev.D, time.Now(), false)
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

// get reads JSON from the API; with an error, the status says why, when there's one.
func (s *scheduler) get(ctx context.Context, path string, v any) (int, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", s.base+path, nil)
	req.Header.Set("Authorization", "Bearer "+s.token)
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return resp.StatusCode, fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	return resp.StatusCode, json.NewDecoder(resp.Body).Decode(v)
}

func (s *scheduler) setLive(live bool, problem string) {
	s.mu.Lock()
	s.live, s.liveErr = live, clip(problem, 300)
	s.mu.Unlock()
	s.report()
}

// ---- state for the widget, and kept between restarts

type ruleView struct {
	ID       string      `json:"id"`
	Name     string      `json:"name,omitempty"`
	Enabled  bool        `json:"enabled"`
	Paused   bool        `json:"paused"`
	Kind     string      `json:"kind"`
	Sentence string      `json:"sentence"`
	State    string      `json:"state"` // broken, disabled, paused, running, firing, pending, met, watching, waiting or done
	Next     time.Time   `json:"next,omitzero"`
	Skip     time.Time   `json:"skip,omitzero"`
	Last     time.Time   `json:"last,omitzero"`
	Result   string      `json:"result,omitempty"`
	OK       bool        `json:"ok"`
	Problem  string      `json:"problem,omitempty"`
	Def      *ruleDef    `json:"def,omitempty"`    // the rule as JSON, when it reads, for the editor
	Alerts   []alertView `json:"alerts,omitempty"` // query rules: firing first, then pending, then resolved
	From     string      `json:"from"`             // records (the widget edits it), slo (an SLO's) or setting
	Severity string      `json:"severity"`         // what its first notice's tone makes it: critical, warning or info
	Title    string      `json:"title"`            // its name, or the start of its sentence
	Note     string      `json:"note,omitempty"`   // what's wrong with it, else how its last run went
}

type alertView struct {
	*alert
	Silenced string `json:"silenced,omitempty"` // the silence that keeps its notifications in
	Held     bool   `json:"held,omitempty"`     // quiet hours hold its notification
}

func (s *scheduler) view(r *rule) ruleView {
	v := ruleView{ID: r.ID, Name: r.Name, Enabled: r.enabled, Paused: r.st.Paused, Kind: r.kind, Sentence: r.sentence,
		Last: r.st.Last, Result: r.st.Result, OK: r.st.OK, Problem: r.problem, From: r.from, Title: r.title()}
	if r.problem == "" {
		v.Def = &r.ruleDef
	}
	if r.sched != nil && r.problem == "" && r.enabled {
		v.Next = r.next
		if !r.st.Skip.IsZero() && r.st.Skip.Equal(r.next) {
			v.Skip, v.Next = r.next, r.sched.next(r.next)
		}
	}
	if v.Problem == "" && len(r.feeds) > 0 && !s.live {
		v.Problem = s.liveErr
	}
	for _, f := range r.feeds {
		if why := s.unreadable[f]; v.Problem == "" && why != "" {
			v.Problem = why
		}
	}
	v.Problem = cmp.Or(v.Problem, r.queryErr)
	v.Note = cmp.Or(v.Problem, v.Result)
	rank := map[string]int{"firing": 0, "pending": 1, "resolved": 2}
	severity := "info" // what silences match: the tone of its first notice
	if i := slices.IndexFunc(r.Do, func(st step) bool { return st.Notify != "" }); i >= 0 {
		severity = severityOf(r.Do[i].Tone)
	}
	v.Severity = severity
	for key, a := range r.st.Alerts {
		if r.enabled && r.problem == "" {
			v.Alerts = append(v.Alerts, alertView{alert: a, Silenced: s.silencedBy(alertLabels(r.ID, a.Labels, severity), s.clock()),
				Held: slices.ContainsFunc(s.box.Held, func(h outItem) bool { return h.Rule == r.ID && h.Key == key })})
		}
	}
	slices.SortFunc(v.Alerts, func(a, b alertView) int {
		return cmp.Or(rank[a.State]-rank[b.State], a.Since.Compare(b.Since), strings.Compare(labelsText(a.Labels), labelsText(b.Labels)))
	})
	v.Alerts = v.Alerts[:min(len(v.Alerts), 50)]
	firing := slices.ContainsFunc(v.Alerts, func(a alertView) bool { return a.State == "firing" })
	switch {
	case r.problem != "":
		v.State = "broken"
	case !r.enabled:
		v.State = "disabled"
	case r.st.Paused:
		v.State = "paused"
	case r.running:
		v.State = "running"
	case r.kind == "query" && firing:
		v.State = "firing"
	case r.kind == "query" && slices.ContainsFunc(v.Alerts, func(a alertView) bool { return a.State == "pending" }):
		v.State = "pending"
	case r.kind == "data" && r.met:
		v.State = "met"
	case r.kind == "data" || r.kind == "query":
		v.State = "watching"
	case v.Next.IsZero():
		v.State = "done"
	default:
		v.State = "waiting"
	}
	return v
}

// report prints the state when it changed.
func (s *scheduler) report() {
	s.mu.Lock()
	defer s.mu.Unlock()
	views := []ruleView{}
	for _, r := range s.rules {
		views = append(views, s.view(r))
	}
	type silenceView struct {
		*silence
		Ends   time.Time `json:"ends"`
		Active bool      `json:"active"`
	}
	silences, set := []silenceView{}, s.alerting()
	for _, sl := range set.silences {
		silences = append(silences, silenceView{sl, sl.until, s.clock().Before(sl.until)})
	}
	alerts := flatAlerts(views)
	firing := []map[string]any{}
	for _, a := range alerts {
		if a["state"] == "firing" {
			firing = append(firing, a)
		}
	}
	type historyView struct {
		runRecord
		Result string `json:"result,omitempty"` // how it went, in a few words
	}
	history := []historyView{}
	for _, h := range s.history {
		v := historyView{runRecord: h}
		if len(h.Steps) > 0 {
			v.Result = resultOf(h)
		}
		history = append(history, v)
	}
	out := map[string]any{"rules": views, "history": history, "notices": s.notices, "problem": strings.Trim(s.problem+"; "+s.recErr, "; "),
		"routes": set.routes, "silences": silences, "quiet": set.quiet, "alerts": alerts, "firing": firing}
	if n := len(s.box.Held); n > 0 { // only when quiet hours hold some
		out["held"] = n
	}
	b, _ := json.Marshal(out)
	if bytes.Equal(b, s.printed) {
		return
	}
	s.printed = b
	s.out.Write(append(b, '\n'))
	s.saveLocked()
}

type savedState struct {
	Alive   time.Time            `json:"alive"`
	Rules   map[string]ruleState `json:"rules"`
	History []runRecord          `json:"history"`
	Notices []notice             `json:"notices"`
	Out     outbox               `json:"out"`
}

func (s *scheduler) save() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saveLocked()
}

func (s *scheduler) saveLocked() {
	if s.keep == "" {
		return
	}
	st := savedState{Alive: time.Now(), Rules: map[string]ruleState{}, History: s.history, Notices: s.notices, Out: s.box}
	for _, r := range s.rules {
		st.Rules[r.ID] = r.st
	}
	b, _ := json.Marshal(st)
	if _, err := os.Stat(s.keep); err != nil {
		return // its folder went with its source, which was removed
	}
	if err := writeAtomic(filepath.Join(s.keep, "state.json"), b); err != nil {
		log.Printf("scheduler: keeping its state: %v", err)
	}
}

// load takes the state the engine before this one kept.
func (s *scheduler) load() {
	if s.keep == "" {
		return
	}
	b, err := os.ReadFile(filepath.Join(s.keep, "state.json"))
	var st savedState
	if err != nil || json.Unmarshal(b, &st) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.alive = st.Alive
	if st.History != nil {
		s.history, s.notices = st.History, st.Notices
	}
	s.box = st.Out
	s.box.init()
	for id, rs := range st.Rules {
		if r := s.byID[id]; r != nil {
			if rs.Result == "running" {
				rs.Result, rs.OK = "stopped: the scheduler restarted while it ran", false
			}
			r.st = rs
		}
	}
}

// ---- run now, pause, resume and skip, from the widget through the module's actions

func (s *scheduler) listen(ctx context.Context) error {
	sock := filepath.Join(s.dir, "control.sock")
	os.Remove(sock) // left by the engine before this one
	l, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false) // the next engine may already have its own there
	go func() {
		<-ctx.Done()
		l.Close()
	}()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				c.SetDeadline(time.Now().Add(5 * time.Second))
				line, _ := bufio.NewReader(io.LimitReader(c, 512)).ReadString('\n')
				reply, err := s.command(strings.TrimSpace(line))
				if err != nil {
					reply = "error: " + err.Error()
				}
				io.WriteString(c, reply+"\n")
			}()
		}
	}()
	return nil
}

// command does what an action asks: "run r1", "pause r1", "resume r1" or "skip r1".
func (s *scheduler) command(line string) (string, error) {
	cmd, rest, _ := strings.Cut(line, " ")
	id, arg, _ := strings.Cut(rest, " ")
	s.mu.Lock()
	r := s.byID[id]
	if r == nil {
		s.mu.Unlock()
		return "", fmt.Errorf("there's no rule %q", id)
	}
	if r.problem != "" {
		s.mu.Unlock()
		return "", errors.New("the rule can't run: " + r.problem)
	}
	reply := ""
	var err error
	var ev *alertEvent // incident: the alert it's for
	switch cmd {
	case "incident":
		for _, a := range r.st.Alerts {
			if alertID(a) == arg {
				e := s.alertEvent(r, a, a.State)
				ev = &e
			}
		}
		if ev == nil {
			err = errors.New("that alert isn't there any more")
		}
	case "run":
	case "pause":
		r.st.Paused, reply = true, "Paused "+r.title()
	case "resume":
		r.st.Paused, r.st.Skip, r.st.SkipOnce, reply = false, time.Time{}, false, "Resumed "+r.title()
	case "skip":
		switch {
		case r.kind == "data" || r.kind == "query":
			r.st.SkipOnce, reply = true, "It will skip the next time it fires"
		case !r.enabled || r.next.IsZero():
			err = errors.New("it has no next run to skip")
		case r.st.Skip.Equal(r.next):
			err = fmt.Errorf("it already skips the run of %s; resume to undo that", s.when(r.next))
		default:
			r.st.Skip, reply = r.next, "It will skip the run of "+s.when(r.next)
		}
	default:
		err = fmt.Errorf("unknown command %q: use run, pause, resume, skip or incident", cmd)
	}
	s.mu.Unlock()
	if ev != nil {
		res, ok := s.incident(s.ctx, r, step{Incident: &incidentStep{}}, ev.vars)
		if !ok {
			return "", errors.New(res)
		}
		return strings.ToUpper(res[:1]) + res[1:], nil
	}
	if cmd == "run" && err == nil {
		if err = s.start(r, "run now, from the widget", true); err == nil {
			reply = "Running " + r.title()
		}
	}
	if err != nil {
		return "", err
	}
	s.report()
	return reply, nil
}

// tellEngine sends a command to the running engine and returns its reply.
func tellEngine(dir, cmd, id string) (string, error) {
	if id == "" {
		return "", errors.New("which rule? It needs the rule's id")
	}
	if err := privateDir(dir, 0o022); err != nil { // a folder someone else may write: its socket may not be the engine's
		return "", fmt.Errorf("the scheduler isn't running: %v", err)
	}
	c, err := net.DialTimeout("unix", filepath.Join(dir, "control.sock"), 3*time.Second)
	if err != nil {
		return "", fmt.Errorf("the scheduler isn't running: %v", err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(c, "%s %s\n", cmd, id)
	reply, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("no answer from the scheduler: %v", err)
	}
	reply = strings.TrimSpace(reply)
	if msg, ok := strings.CutPrefix(reply, "error: "); ok {
		return "", errors.New(msg)
	}
	return reply, nil
}
