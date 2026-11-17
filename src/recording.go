package unidash

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"time"
)

// Recording rules (Server settings → History): metric queries the server evaluates on a
// schedule, saving each series' value as a line of the built-in log feed server/recorded,
// labeled rule and with the series' labels, and the value as the field value. Long charts and
// alerts then read a few recorded points instead of every line again:
//   last_over_time({feed="server/recorded", rule="errors"} | unwrap value [5m]) by (unit)

const recordedModule = "recorded"

var recordedManifest = Manifest{Name: "Recorded", Description: "The values of the server's recording rules.", Keep: 200,
	Size: [2]int{6, 4}, Capabilities: []string{"read"}, Logs: &LogSpec{AnyLabels: true}}

// builtinModules are the server's own feeds, server/<id>, which no source may be named after.
var builtinModules = map[string]*Manifest{selfModule: &selfManifest, pushModule: &pushManifest, recordedModule: &recordedManifest, auditModule: &auditManifest}

func init() {
	if err := recordedManifest.check(recordedModule); err != nil {
		panic(err)
	}
}

// A RecordingRule is a metric query evaluated every Every seconds.
type RecordingRule struct {
	Name  string `json:"name"`
	Query string `json:"query"`
	Every int64  `json:"every"`
	Org   int    `json:"org,omitempty"` // 0 = 1; it reads and records that organization's lines
	Prov         // from a provisioning file? See provision.go
}

var ruleNameRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_:-]{0,63}$`)

func checkRecording(rules []RecordingRule) error {
	if len(rules) > 100 {
		return errors.New("at most 100 recording rules")
	}
	seen := map[string]bool{}
	for i, r := range rules {
		if !ruleNameRe.MatchString(r.Name) || seen[r.Name] {
			return fmt.Errorf("rule %d: give each rule its own name: letters, digits, _, : and -", i+1)
		}
		seen[r.Name] = true
		if r.Every < 15 || r.Every > 86400 {
			return fmt.Errorf("rule %s: every is 15 seconds to a day", r.Name)
		}
		e, err := parseLogQL(r.Query)
		tq, err := asTraceQL(r.Query, err) // traceql.go: TraceQL metrics too
		if err != nil {
			return fmt.Errorf("rule %s: %w", r.Name, err)
		}
		if _, isLog := e.(*lqLogExpr); isLog || tq != nil && tq.Metrics == nil {
			return fmt.Errorf("rule %s: give a metric query, like sum by (unit) (rate({module=\"logs\"}[5m])) or { kind = server } | rate() by (resource.service.name)", r.Name)
		}
	}
	return nil
}

// recordingLoop runs the rules when they're due, until the server stops.
func (s *Server) recordingLoop() {
	last := map[string]time.Time{}
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
		}
		if !s.holds("rules") { // in a cluster, another instance runs them (lease.go)
			continue
		}
		var rules []RecordingRule
		s.st.view(func(st *State) { rules = append(rules, st.Recording...) })
		now := time.Now()
		for _, r := range rules {
			key := strconv.Itoa(orgID(r.Org)) + " " + r.Name // names are each organization's own
			if now.Sub(last[key]) < time.Duration(r.Every)*time.Second {
				continue
			}
			last[key] = now
			if err := s.recordRule(s.ctx, r, now); err != nil {
				s.hub.setStatus(s.hub.ensureIn(orgID(r.Org), "server/"+recordedModule, recordedModule, false), false, "rule "+r.Name+": "+clip(err.Error(), 200))
			}
		}
	}
}

// recordRule evaluates one rule at now and saves its series' values.
func (s *Server) recordRule(ctx context.Context, r RecordingRule, now time.Time) error {
	ls := s.hub.logs.Load()
	if ls == nil {
		return errors.New("the log store isn't open")
	}
	expr, err := parseLogQL(r.Query)
	tq, err := asTraceQL(r.Query, err)
	if err != nil {
		return err
	}
	to := now.UnixNano()
	step := r.Every * 1e9
	org := orgID(r.Org) // it reads its organization's lines and history only (orgs.go)
	see := func(st *logStream) bool { return orgID(st.org) == org }
	q := &runQuery{ls: ls, see: see, history: s.historyFor(ctx, func(feed string) bool { return sameOrg(org, s.feedOrg(feed)) }), from: to - step, to: to, step: step}
	var res *queryResult
	if tq != nil {
		q.from = to // a TraceQL metric is counted over its step, the one ending now
		res, err = q.runTraceQL(ctx, tq)
	} else {
		res, err = q.run(ctx, expr)
	}
	if err != nil {
		return err
	}
	ts := now.UTC().Format(time.RFC3339Nano)
	entry := func(labels map[string]string, v float64) rcvEntry {
		l := map[string]string{"rule": r.Name}
		for k, x := range labels {
			if k != "feed" && k != "module" && k != "agent" && k != "level" { // the recorded feed's own
				l[labelName(k)] = x // TraceQL's by labels have dots
			}
		}
		return rcvEntry{TS: ts, Line: fmt.Sprint(v), Level: "info", Labels: l, Fields: map[string]any{"value": v}}
	}
	var lines []rcvEntry
	if res.Kind == "scalar" {
		lines = append(lines, entry(nil, *res.Scalar))
	}
	for _, sr := range res.Series {
		if n := len(sr.Points); n > 0 && sr.Points[n-1].T == to { // only series with a value now
			lines = append(lines, entry(sr.Labels, sr.Points[n-1].V))
		}
	}
	if len(lines) == 0 {
		return nil
	}
	msg, _ := json.Marshal(map[string]any{"lines": lines})
	f := s.hub.ensureIn(org, "server/"+recordedModule, recordedModule, false)
	f.setKeep(recordedManifest.Keep)
	s.hub.publish(f, msg)
	return nil
}

// getRecording lists the recording rules of the request's organization.
func (s *Server) getRecording(w http.ResponseWriter, r *http.Request) {
	rules := []RecordingRule{}
	org := s.orgOf(r)
	s.st.view(func(st *State) {
		for _, x := range st.Recording {
			if sameOrg(org, orgID(x.Org)) {
				rules = append(rules, x)
			}
		}
	})
	writeJSON(w, map[string]any{"rules": rules, "presets": map[string][]RecordingRule{"span metrics": spanMetricsRules}})
}

// spanMetricsRules is the Span metrics preset (Settings → Recording rules): each service's requests and errors a
// second and its duration quantiles (seconds), from the spans it served.
var spanMetricsRules = []RecordingRule{
	{Name: "span_requests", Query: `{ kind = server || kind = consumer } | rate() by (resource.service.name)`, Every: 60},
	{Name: "span_errors", Query: `{ (kind = server || kind = consumer) && status = error } | rate() by (resource.service.name)`, Every: 60},
	{Name: "span_duration", Query: `{ kind = server || kind = consumer } | quantile_over_time(duration, 0.5, 0.95, 0.99) by (resource.service.name)`, Every: 60},
}

func (s *Server) putRecording(w http.ResponseWriter, r *http.Request) {
	var in struct{ Rules []RecordingRule }
	if !readJSON(w, r, &in) {
		return
	}
	if err := checkRecording(in.Rules); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	org := max(s.orgOf(r), 1)
	err := s.st.update(func(st *State) error {
		// Provisioned rules keep their mark (the client's doesn't count) and, unless editable, stay as they are.
		// Other organizations' rules stay as they are.
		old := map[string]RecordingRule{}
		var others []RecordingRule
		for _, r := range st.Recording {
			if orgID(r.Org) == org {
				old[r.Name] = r
			} else {
				others = append(others, r)
			}
		}
		for i, r := range in.Rules {
			o, had := old[r.Name]
			delete(old, r.Name)
			in.Rules[i].Prov, in.Rules[i].Org = o.Prov, orgTag(org)
			if had && (o.Query != r.Query || o.Every != r.Every) && o.locked() != nil {
				return o.locked()
			}
		}
		for _, o := range old {
			if err := o.locked(); err != nil {
				return err
			}
		}
		st.Recording = append(others, in.Rules...)
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
