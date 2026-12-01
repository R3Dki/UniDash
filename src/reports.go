package unidash

// Reports: a dashboard drawn as PDF and/or PNG (report_render.go) for a time range, now (Report now) or on a schedule,
// daily, weekly or monthly at a time of day in a time zone, sent through a notify source: the files attached where
// its channels take them, and a link to a snapshot of the same data for the others. A report runs as its owner, so it
// never shows more than they may see, and sends only through sources they may press Send on. Reports belong to an
// organization; their makers and its admins change them. Scheduled ones run on the holder of the rules lease in a
// cluster (lease.go), one at a time. See docs/reports.md.

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Report struct {
	ID        string              `json:"id"`
	Name      string              `json:"name"`
	Dashboard string              `json:"dashboard"`       // its slug
	Vars      map[string][]string `json:"vars,omitempty"`  // the dashboard's variables; left out, their defaults
	Time      *TimeRange          `json:"time,omitempty"`  // nil = the dashboard's time range
	Formats   []string            `json:"formats"`         // "pdf" and/or "png"
	Paper     string              `json:"paper,omitempty"` // "a4" (default) or "letter"
	Landscape bool                `json:"landscape,omitempty"`
	Width     int                 `json:"width,omitempty"`    // a PNG's width in pixels; 0 = 1200
	Theme     string              `json:"theme,omitempty"`    // "" = the dashboard's colors, or a bundled theme's name, like Daylight for paper
	Every     string              `json:"every,omitempty"`    // "daily", "weekly" or "monthly"; "" = only by hand
	At        string              `json:"at,omitempty"`       // the time of day, like 08:00
	Day       string              `json:"day,omitempty"`      // weekly: mon … sun; monthly: 1 … 28, or last
	TZ        string              `json:"tz,omitempty"`       // an IANA time zone; "" = the server's
	Send      string              `json:"send,omitempty"`     // a notify source, like server/notify; "" = made but not sent
	Channels  string              `json:"channels,omitempty"` // its channels, comma-separated; "" = its defaults
	Message   string              `json:"message,omitempty"`  // text sent with it
	Keep      int                 `json:"keep,omitempty"`     // days its files and snapshot are kept; 0 = 30
	Paused    bool                `json:"paused,omitempty"`
	Owner     string              `json:"owner"`               // it runs as this user
	Org       int                 `json:"org,omitempty"`       // 0 = 1
	Created   int64               `json:"created,omitempty"`   // unix seconds: its first scheduled run is after this
	Confirmed int64               `json:"confirmed,omitempty"` // unix seconds it was last saved: its dashboard as it was then runs as its owner
	Prov                          // from a provisioning file? See provision_server.go
}

// ReportRun is how a report's last run went.
type ReportRun struct {
	T      int64    `json:"t"` // unix seconds
	OK     bool     `json:"ok"`
	Result string   `json:"result"`
	By     string   `json:"by"`              // "schedule", or who pressed Report now
	Link   string   `json:"link,omitempty"`  // its snapshot
	Files  []string `json:"files,omitempty"` // its files, at /api/reports/files/…, until they expire
}

const (
	reportsPerOrg = 200
	reportMissed  = 6 * time.Hour // a run missed while the server was down still happens this long after it was due
)

var (
	reportIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	weekdayOf  = map[string]time.Weekday{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}
)

// runAs is who an internal request acts as (auth.go reads it): a report's owner in its organization.
type runAsKey struct{}

type runAs struct {
	user string
	org  int
}

func (rp *Report) loc() *time.Location {
	if l, err := time.LoadLocation(rp.TZ); err == nil && rp.TZ != "" {
		return l
	}
	return time.Local
}

// check checks a report's own settings; who may make it is checked by its handlers.
func (rp *Report) check() error {
	rp.Name = strings.TrimSpace(rp.Name)
	switch {
	case rp.Name == "" || len(rp.Name) > 100:
		return errors.New("the name must be 1 to 100 characters")
	case len(rp.Formats) == 0 || len(rp.Formats) > 2 || slices.ContainsFunc(rp.Formats, func(f string) bool { return f != "pdf" && f != "png" }):
		return errors.New(`formats is "pdf", "png" or both`)
	case rp.Paper != "" && pageSizes[rp.Paper] == [2]float64{}:
		return errors.New("paper is a4 or letter")
	case rp.Width != 0 && (rp.Width < 400 || rp.Width > 4000):
		return errors.New("a PNG is 400 to 4000 pixels wide")
	case rp.Theme != "" && bundledTheme(rp.Theme) == nil:
		return errors.New("theme is left out for the dashboard's, or the name of a theme that comes with UniDash, like Daylight")
	case rp.Keep < 0 || rp.Keep > 365:
		return errors.New("keep is 1 to 365 days")
	case len(rp.Message) > 2000:
		return errors.New("the message is up to 2000 characters")
	case len(rp.Vars) > 50:
		return errors.New("too many variables")
	case rp.TZ != "" && func() bool { _, err := time.LoadLocation(rp.TZ); return err != nil }():
		return fmt.Errorf("there's no time zone %q", rp.TZ)
	case strings.ContainsAny(rp.Channels, "\r\n\x00") || len(rp.Channels) > 500:
		return errors.New("channels are names separated by commas")
	}
	if t := rp.Time; t != nil {
		now := time.Now()
		from, ok1 := rangeTime(t.From, now)
		to, ok2 := rangeTime(t.To, now)
		if !ok1 || !ok2 || !from.Before(to) {
			return errors.New(`the time range is "now", "now-24h" (s, m, h, d or w) or an RFC 3339 time each, from before to`)
		}
	}
	switch rp.Every {
	case "":
	case "daily", "weekly", "monthly":
		if _, err := clockOf(cmp.Or(rp.At, "08:00")); err != nil {
			return err
		}
		if rp.Every == "weekly" {
			if _, ok := weekdayOf[strings.ToLower(rp.Day)]; !ok {
				return errors.New("a weekly report needs its day: mon, tue, wed, thu, fri, sat or sun")
			}
		}
		if n, err := strconv.Atoi(rp.Day); rp.Every == "monthly" && rp.Day != "last" && (err != nil || n < 1 || n > 28) {
			return errors.New("a monthly report needs its day: 1 to 28, or last")
		}
	default:
		return errors.New("every is daily, weekly, monthly, or left out to make it only by hand")
	}
	if rp.Send != "" && (!strings.HasPrefix(rp.Send, "server/") || !validFeed(rp.Send)) {
		return errors.New("send is a notify source, like server/notify")
	}
	for k, v := range rp.Vars {
		if !varRe.MatchString(k) || len(v) > 100 {
			return fmt.Errorf("bad variable %q", k)
		}
	}
	return nil
}

// next is when the report is due after t, or zero when it has no schedule or won't run (its owner was deleted).
func (rp *Report) next(after time.Time) time.Time {
	if _, gone := deletedName(rp.Owner); rp.Every == "" || rp.Paused || gone {
		return time.Time{}
	}
	loc := rp.loc()
	c, _ := clockOf(cmp.Or(rp.At, "08:00"))
	d := after.In(loc)
	for i := range 370 {
		day := time.Date(d.Year(), d.Month(), d.Day()+i, 0, 0, 0, 0, loc)
		ok := rp.Every == "daily"
		switch rp.Every {
		case "weekly":
			ok = day.Weekday() == weekdayOf[strings.ToLower(rp.Day)]
		case "monthly":
			n, _ := strconv.Atoi(rp.Day)
			ok = rp.Day == "last" && lastDay(day) || n == day.Day()
		}
		if t := wall(day, c, loc); ok && t.After(after) {
			return t
		}
	}
	return time.Time{}
}

// window is the report's time range at now, in unix ms: its own, else its dashboard's, else the last 6 hours.
func (rp *Report) window(d *Dashboard, now time.Time) (int64, int64) {
	t := cmp.Or(rp.Time, d.Time, &TimeRange{From: "now-6h", To: "now"})
	from, ok1 := rangeTime(t.From, now)
	to, ok2 := rangeTime(t.To, now)
	if !ok1 || !ok2 || !from.Before(to) {
		from, to = now.Add(-6*time.Hour), now
	}
	return from.UnixMilli(), to.UnixMilli()
}

// ---- the API

func (s *Server) reportRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /reports", func(w http.ResponseWriter, r *http.Request) { // the page; reports.js draws it
		index, _ := webFiles.ReadFile("web/index.html")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(index)
	})
	mux.HandleFunc("GET /api/reports", s.listReports)
	mux.HandleFunc("POST /api/reports", s.need(func(u *User) bool { return u.Admin || u.Edit }, s.createReport))
	mux.HandleFunc("POST /api/reports/preview", s.need(func(u *User) bool { return u.Admin || u.Edit }, s.previewReport))
	mux.HandleFunc("PUT /api/reports/{id}", s.putReport)
	mux.HandleFunc("DELETE /api/reports/{id}", s.deleteReport)
	mux.HandleFunc("POST /api/reports/{id}/run", s.runReportNow)
	mux.HandleFunc("GET /api/reports/files/{key}/{name}", s.getReportFile) // no login: the key is the permission
}

// reportView is a report as the list shows it: with its last run and when it's next due.
type reportView struct {
	*Report
	Run  *ReportRun `json:"run,omitempty"`
	Next int64      `json:"next,omitempty"` // unix seconds
	Edit bool       `json:"edit"`
}

func (s *Server) listReports(w http.ResponseWriter, r *http.Request) {
	name, u := s.who(r)
	if u == nil {
		http.Error(w, "login required", http.StatusUnauthorized)
		return
	}
	out := []reportView{}
	s.st.view(func(st *State) {
		for _, rp := range st.Reports {
			if orgID(rp.Org) != u.inOrg() || !u.Admin && rp.Owner != name {
				continue
			}
			v := reportView{Report: rp, Run: st.ReportRuns[rp.ID], Edit: rp.Prov.locked() == nil}
			base := time.Unix(rp.Created, 0)
			if v.Run != nil && v.Run.By == "schedule" {
				base = time.Unix(v.Run.T, 0)
			}
			if n := rp.next(base); !n.IsZero() {
				v.Next = max(n.Unix(), time.Now().Unix())
			}
			out = append(out, v)
		}
	})
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	writeJSON(w, out)
}

// checkMaker checks that rp's owner may make it: see its dashboard and press Send on its notify source.
func (s *Server) checkMaker(rp *Report) error {
	if gone, ok := deletedName(rp.Owner); ok { // auth.go deleteUser
		return fmt.Errorf("it runs as a deleted user (%s): an admin must pick its owner", gone)
	}
	req := s.asOwner(context.Background(), rp)
	name, u := s.who(req)
	if u == nil {
		return fmt.Errorf("there's no user %q", rp.Owner)
	}
	var d *Dashboard
	s.st.view(func(st *State) { d = st.Dashboards[rp.Dashboard] })
	if d == nil || u.access(name, d) == "" {
		return fmt.Errorf("there's no dashboard %q", rp.Dashboard)
	}
	// It runs with the owner's rights: someone else who may edit the dashboard could add a panel of what only the
	// owner may see, for the report to carry to its channels. Such a change waits until the report is saved again.
	if d.SavedBy != "" && d.SavedBy != rp.Owner && d.SavedBy != "provisioning" && d.Saved > cmp.Or(rp.Confirmed, rp.Created) {
		return fmt.Errorf("%s changed the dashboard since the report was saved, and it runs as %s: save the report again to send the dashboard as it is now", d.SavedBy, rp.Owner)
	}
	if rp.Send != "" {
		if !s.allowed(req, rp.Send, "send") {
			return fmt.Errorf("%s may not send through %s: they need its Send action", name, rp.Send)
		}
		if m := s.manifest(s.moduleOf(rp.Send)); m == nil || !m.hasAction("send") {
			return fmt.Errorf("%s isn't a notify source: its module has no send action", rp.Send)
		}
	}
	return nil
}

// asOwner is a request acting as the report's owner in its organization, for running handlers as them.
func (s *Server) asOwner(ctx context.Context, rp *Report) *http.Request {
	ctx = context.WithValue(ctx, runAsKey{}, runAs{user: rp.Owner, org: orgID(rp.Org)})
	req, _ := http.NewRequestWithContext(ctx, "GET", "/api/reports", nil)
	req.RemoteAddr = "127.0.0.1:0"
	return req
}

func (s *Server) createReport(w http.ResponseWriter, r *http.Request) {
	var rp Report
	if !readJSON(w, r, &rp) {
		return
	}
	name, u := s.who(r)
	rp.Owner, rp.Org, rp.Created, rp.Confirmed, rp.Prov = name, orgTag(u.inOrg()), time.Now().Unix(), time.Now().Unix(), Prov{}
	if err := rp.check(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.checkMaker(&rp); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	err := s.st.update(func(st *State) error {
		n := 0
		for _, x := range st.Reports {
			if orgID(x.Org) == orgID(rp.Org) {
				n++
			}
		}
		if n >= reportsPerOrg {
			return fmt.Errorf("an organization has up to %d reports", reportsPerOrg)
		}
		if st.Reports == nil {
			st.Reports = map[string]*Report{}
		}
		base := cmp.Or(slugify(rp.Name), "report")
		rp.ID = base
		for i := 2; st.Reports[rp.ID] != nil; i++ {
			rp.ID = fmt.Sprintf("%s-%d", base, i)
		}
		st.Reports[rp.ID] = &rp
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	poke(reportWake)
	writeJSON(w, rp)
}

// changeReport runs fn on a copy of the report r may change: its owner's, or any of the organization's for its admins.
func (s *Server) changeReport(w http.ResponseWriter, r *http.Request, fn func(st *State, rp *Report) error) {
	name, u := s.who(r)
	if u == nil {
		http.Error(w, "login required", http.StatusUnauthorized)
		return
	}
	err := s.st.update(func(st *State) error {
		old := st.Reports[r.PathValue("id")]
		if old == nil || orgID(old.Org) != u.inOrg() || !u.Admin && old.Owner != name {
			return errNotFound
		}
		rp := *old
		return fn(st, &rp)
	})
	if err != nil {
		httpError(w, err)
		return
	}
	poke(reportWake)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) putReport(w http.ResponseWriter, r *http.Request) {
	var in Report
	if !readJSON(w, r, &in) {
		return
	}
	name, u := s.who(r)
	if u == nil {
		http.Error(w, "login required", http.StatusUnauthorized)
		return
	}
	var old *Report
	s.st.view(func(st *State) {
		if x := st.Reports[r.PathValue("id")]; x != nil && orgID(x.Org) == u.inOrg() && (u.Admin || x.Owner == name) {
			c := *x
			old = &c
		}
	})
	if old == nil {
		http.Error(w, "no such report", http.StatusNotFound)
		return
	}
	owner := old.Owner
	if u.Admin && in.Owner != "" && in.Owner != old.Owner { // admins hand a report over, to a member (orgs.go)
		var ok bool
		s.st.view(func(st *State) { ok = mayActAs(u, st.Users[in.Owner], orgID(old.Org)) })
		if !ok {
			http.Error(w, "the new owner must be a member of the report's organization, and only a server admin hands one to a server admin", http.StatusBadRequest)
			return
		}
		owner = in.Owner
	}
	in.ID, in.Owner, in.Org, in.Created, in.Confirmed, in.Prov = old.ID, owner, old.Org, old.Created, time.Now().Unix(), old.Prov
	if in.Every != old.Every || in.At != old.At || in.Day != old.Day || in.TZ != old.TZ || old.Paused && !in.Paused {
		in.Created = time.Now().Unix() // a new schedule starts from now, not from the runs it would have had
	}
	if err := in.check(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.checkMaker(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.changeReport(w, r, func(st *State, rp *Report) error {
		st.Reports[rp.ID] = &in
		return nil
	})
}

func (s *Server) deleteReport(w http.ResponseWriter, r *http.Request) {
	s.changeReport(w, r, func(st *State, rp *Report) error {
		delete(st.Reports, rp.ID)
		delete(st.ReportRuns, rp.ID)
		return nil
	})
}

// runReportNow makes and sends a report now, as its owner: Report now.
func (s *Server) runReportNow(w http.ResponseWriter, r *http.Request) {
	name, u := s.who(r)
	if u == nil {
		http.Error(w, "login required", http.StatusUnauthorized)
		return
	}
	var rp *Report
	s.st.view(func(st *State) {
		if x := st.Reports[r.PathValue("id")]; x != nil && orgID(x.Org) == u.inOrg() && (u.Admin || x.Owner == name) {
			c := *x
			rp = &c
		}
	})
	if rp == nil {
		http.Error(w, "no such report", http.StatusNotFound)
		return
	}
	if !snapAllowed(name, time.Now().Unix()) {
		http.Error(w, "too many reports and snapshots: try again in a minute", http.StatusTooManyRequests)
		return
	}
	run := s.runReport(r.Context(), rp, name)
	if !run.OK {
		http.Error(w, run.Result, http.StatusUnprocessableEntity)
		return
	}
	writeJSON(w, run)
}

// previewReport draws a report from its settings (saved or not) as the viewer sees it, without sending it: {report
// settings, "format": "pdf" or "png"}. The file comes back as it is, or with "link": true it's kept 10 minutes and the
// answer is {"url"}, for the page to show a PDF in a frame (its policy frames no blob: URLs).
func (s *Server) previewReport(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Report
		Format string `json:"format"`
		Link   bool   `json:"link"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	name, u := s.who(r)
	rp := in.Report
	rp.Owner, rp.Org, rp.Formats = name, orgTag(u.inOrg()), []string{cmp.Or(in.Format, "pdf")}
	if strings.TrimSpace(rp.Name) == "" { // a report not named yet is titled as its dashboard
		s.st.view(func(st *State) {
			if d := st.Dashboards[rp.Dashboard]; d != nil {
				rp.Name = d.Name
			}
		})
		rp.Name = cmp.Or(rp.Name, "Preview")
	}
	if err := rp.check(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !snapAllowed(name, time.Now().Unix()) {
		http.Error(w, "too many reports and snapshots: try again in a minute", http.StatusTooManyRequests)
		return
	}
	now := time.Now()
	files, _, _, err := s.makeReport(r, &rp, now)
	if err != nil {
		httpError(w, err)
		return
	}
	if in.Link {
		db, err := s.reportDB()
		if err == nil {
			key := rand.Text()
			_, err = db.Exec(`INSERT INTO _report_files (key, name, type, t, expires, data) VALUES (?, ?, ?, ?, ?, ?)`,
				key, files[0].name, files[0].typ, now.Unix(), now.Add(10*time.Minute).Unix(), files[0].data)
			if err == nil {
				writeJSON(w, map[string]string{"url": "/api/reports/files/" + key + "/" + files[0].name})
				return
			}
		}
		httpError(w, err)
		return
	}
	w.Header().Set("Content-Type", files[0].typ)
	w.Header().Set("Content-Disposition", `inline; filename="`+files[0].name+`"`)
	w.Write(files[0].data)
}

// ---- making and sending

type reportFile struct {
	name, typ string
	data      []byte
}

// makeReport draws rp's files as r's user gets the data, for its range at now; it also returns the snapshot and its
// background, to keep for the link.
func (s *Server) makeReport(r *http.Request, rp *Report, now time.Time) ([]reportFile, *snapshot, []byte, error) {
	name, u := s.who(r)
	var d *Dashboard
	s.st.view(func(st *State) { d = st.Dashboards[rp.Dashboard] })
	if d == nil || u == nil || u.access(name, d) == "" {
		return nil, nil, nil, fmt.Errorf("%w: no dashboard %q for %s", errNotFound, rp.Dashboard, cmp.Or(name, "nobody"))
	}
	from, to := rp.window(d, now)
	key := rand.Text()
	sn, bg, err := s.takeSnapshot(r, d, key, from, to, rp.Vars)
	if err != nil {
		return nil, nil, nil, err
	}
	sn.Name, sn.By, sn.Created = rp.Name, name, now.Unix()
	rd := &reportData{sn: sn, bg: bg, answers: s.reportAnswers(r, d, sn), builtin: s.reportBuiltins(r, d)}
	if slices.ContainsFunc(d.Widgets, func(w *Widget) bool { return w.Feed == "query" && w.Kind == "dashboards" }) {
		c := &capture{r: r, ctx: r.Context(), budget: 1 << 20}
		if t, err := c.run(s.listDashboards, "GET", "/api/dashboards", nil); err == nil && t.code == http.StatusOK {
			json.Unmarshal(t.body.Bytes(), &rd.dashboards)
		}
	}
	var files []reportFile
	for _, f := range rp.Formats {
		data, err := render(rd, renderOpts{Format: f, Paper: rp.Paper, Landscape: rp.Landscape, Width: rp.Width, Theme: rp.Theme, Loc: rp.loc()})
		if err != nil {
			return nil, nil, nil, err
		}
		files = append(files, reportFile{fileName(d.Slug, now.In(rp.loc()), f), map[string]string{"pdf": "application/pdf", "png": "image/png"}[f], data})
	}
	return files, sn, bg, nil
}

// reportAnswers asks, as r's user, what query panels show that a snapshot doesn't record: TraceQL searches and
// metrics, flame graphs and the service graph, as panel.js asks for them.
func (s *Server) reportAnswers(r *http.Request, d *Dashboard, sn *snapshot) map[string]*panelAnswer {
	out := map[string]*panelAnswer{}
	c := &capture{r: r, ctx: r.Context(), budget: maxSnapshot}
	from, to := strconv.FormatInt(sn.From/1000, 10), strconv.FormatInt((sn.To+999)/1000, 10)
	for _, w := range d.Widgets {
		if w.Feed != "query" {
			continue
		}
		var o struct{ Query, Lang, Viz, Profile string }
		json.Unmarshal(w.Options, &o)
		q := strings.TrimSpace(fillVars(o.Query, sn.Vars))
		var h http.HandlerFunc
		var target, kind string
		switch {
		case o.Viz == "flame" && o.Profile != "":
			h, kind, target = s.getProfileMerge, "flame", "/api/profiles/merge?"+url.Values{"type": {o.Profile}, "q": {cmp.Or(q, "{}")}, "from": {from}, "to": {to}}.Encode()
		case o.Viz == "servicegraph":
			h, kind, target = s.getServiceGraph, "graph", "/api/spans/servicegraph?"+url.Values{"from": {from}, "to": {to}}.Encode()
		case o.Lang == "traceql" && q != "" && traceMetrics.MatchString(q):
			step := strconv.FormatInt(max(1, (sn.To-sn.From)/1000/250), 10)
			h, target = s.getSpanQuery, "/api/spans/query?"+url.Values{"q": {q}, "from": {from}, "to": {to}, "step": {step}}.Encode()
		case o.Lang == "traceql" && q != "":
			h, kind, target = s.getSpanSearch, "traces", "/api/spans/search?"+url.Values{"q": {q}, "from": {from}, "to": {to}, "limit": {"20"}}.Encode()
		default:
			continue
		}
		t, err := c.run(h, "GET", target, nil)
		a := &panelAnswer{}
		switch {
		case err != nil:
			a.Error = err.Error()
		case t.code != http.StatusOK:
			a.Error = clip(strings.TrimSpace(t.body.String()), 300)
		case kind == "flame":
			a.Kind, a.Tree = "flame", &flameGraph{}
			json.Unmarshal(t.body.Bytes(), a.Tree)
		case kind == "graph":
			a.Kind, a.Graph = "graph", &serviceGraph{}
			json.Unmarshal(t.body.Bytes(), a.Graph)
		case kind == "traces":
			var res struct{ Traces []traceFound }
			if json.Unmarshal(t.body.Bytes(), &res) != nil { // a plain list, as Tempo's own form isn't asked for here
				json.Unmarshal(t.body.Bytes(), &res.Traces)
			}
			a.Kind, a.Traces = "traces", res.Traces
		default:
			if json.Unmarshal(t.body.Bytes(), a) != nil {
				a.Error = "the answer isn't what a query panel reads"
			}
		}
		out[w.ID] = a
	}
	return out
}

// reportBuiltins asks, as r's user, for what the built-in on-call widgets show, by widget id: who's on call as the
// report is made. The snapshot has the SLO and incidents widgets' answers (recordOps).
func (s *Server) reportBuiltins(r *http.Request, d *Dashboard) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	c := &capture{r: r, ctx: r.Context(), budget: 4 << 20}
	for _, w := range d.Widgets {
		if w.Feed != "query" {
			continue
		}
		if w.Kind != "oncall" {
			continue
		}
		t, err := c.run(s.loggedIn(s.getOnCall), "GET", "/api/oncall", nil)
		if err == nil && t.code == http.StatusOK && json.Valid(t.body.Bytes()) {
			out[w.ID] = t.body.Bytes()
		}
	}
	return out
}

var traceMetrics = regexp.MustCompile(`\|\s*(rate|count_over_time|sum_over_time|avg_over_time|min_over_time|max_over_time|quantile_over_time|histogram_over_time)\s*\(`)

// runReport makes rp as its owner, keeps its files and snapshot, sends them, and records how it went. by is who
// asked: "schedule", or a user.
func (s *Server) runReport(ctx context.Context, rp *Report, by string) ReportRun {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	now := time.Now()
	run := ReportRun{T: now.Unix(), By: by}
	link, err := s.deliverReport(ctx, rp, now, &run)
	run.OK, run.Link = err == nil, link
	if err != nil {
		run.Result = clip(err.Error(), 500)
	}
	s.st.update(func(st *State) error {
		if st.Reports[rp.ID] == nil {
			return nil
		}
		if st.ReportRuns == nil {
			st.ReportRuns = map[string]*ReportRun{}
		}
		st.ReportRuns[rp.ID] = &run
		return nil
	})
	what := "Sent report " + rp.Name
	if rp.Send == "" {
		what = "Made report " + rp.Name
	}
	if by == "schedule" {
		what += " on its schedule"
	}
	s.logAudit(auditEntry{User: rp.Owner, Via: "report " + rp.ID, What: what, Target: "dashboard:" + rp.Dashboard, OK: run.OK, Error: run.Result, Org: orgID(rp.Org)})
	if !run.OK {
		log.Printf("report %s: %s", rp.ID, run.Result)
	}
	return run
}

func (s *Server) deliverReport(ctx context.Context, rp *Report, now time.Time, run *ReportRun) (string, error) {
	if err := s.checkMaker(rp); err != nil {
		return "", err
	}
	req := s.asOwner(ctx, rp)
	files, sn, bg, err := s.makeReport(req, rp, now)
	if err != nil {
		return "", err
	}
	db, err := s.reportDB()
	if err != nil {
		return "", err
	}
	keep := now.Add(time.Duration(cmp.Or(rp.Keep, 30)) * 24 * time.Hour).Unix()
	snapKey := rand.Text()
	sn.Expires = keep
	if _, err := storeSnapshot(db, snapKey, rp.Dashboard, sn, bg); err != nil {
		return "", err
	}
	fileKey := rand.Text()
	var paths []string
	for _, f := range files {
		if _, err := db.Exec(`INSERT INTO _report_files (key, name, type, t, expires, data) VALUES (?, ?, ?, ?, ?, ?)`,
			fileKey, f.name, f.typ, now.Unix(), keep, f.data); err != nil {
			return "", err
		}
		paths = append(paths, "/api/reports/files/"+fileKey+"/"+f.name)
	}
	run.Files = paths
	var public string
	s.st.view(func(st *State) { public = st.Login.PublicURL })
	link := strings.TrimRight(cmp.Or(public, s.url), "/") + "/s/" + snapKey
	run.Result = "made " + strings.Join(rp.Formats, " and ")
	if rp.Send == "" {
		return link, nil
	}
	text := strings.TrimSpace(rp.Message + "\n\n" + rangeText(sn.From, sn.To, rp.loc()))
	args := map[string]string{"title": rp.Name, "text": clip(text, 4000), "severity": "info", "files": strings.Join(paths, "\n")}
	if strings.HasPrefix(link, "http://") || strings.HasPrefix(link, "https://") {
		args["link"] = link
	}
	if rp.Channels != "" {
		args["channels"] = rp.Channels
	}
	out, err := s.act(ctx, rp.Send, "send", args)
	run.Result = clip(strings.TrimSpace(out), 500)
	if err != nil {
		return link, fmt.Errorf("sending through %s: %w", rp.Send, err)
	}
	return link, nil
}

const reportFileSchema = `CREATE TABLE IF NOT EXISTS _report_files (key TEXT NOT NULL, name TEXT NOT NULL, type TEXT NOT NULL,
	t INTEGER NOT NULL, expires INTEGER NOT NULL, data BLOB NOT NULL, PRIMARY KEY (key, name));`

// reportTables is the database whose _report_files table is known to exist.
var reportTables atomic.Pointer[sql.DB]

// reportDB is where report files are kept: with the snapshots, so a cluster's instances all serve them.
func (s *Server) reportDB() (*sqlDB, error) {
	db, err := s.snapshotDB()
	if err != nil {
		return nil, err
	}
	if reportTables.Load() != db.DB {
		if _, err := db.DB.Exec(map[bool]string{false: reportFileSchema, true: pgSchema(reportFileSchema)}[db.pg]); err != nil {
			return nil, err
		}
		reportTables.Store(db.DB)
	}
	_, err = db.Exec(`DELETE FROM _report_files WHERE expires <= ?`, time.Now().Unix())
	return db, err
}

// getReportFile sends a report's file to anyone with its key: notify modules fetch them to attach.
func (s *Server) getReportFile(w http.ResponseWriter, r *http.Request) {
	db, err := s.reportDB()
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	var typ string
	var data []byte
	err = db.QueryRow(`SELECT type, data FROM _report_files WHERE key = ? AND name = ? AND expires > ?`, r.PathValue("key"), r.PathValue("name"),
		time.Now().Unix()).Scan(&typ, &data)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "no such report file: it may have expired", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", typ)
	w.Header().Set("Content-Disposition", `inline; filename="`+r.PathValue("name")+`"`)
	w.Header().Set("X-Robots-Tag", "noindex")
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'") // UniDash's own pages may frame it (a preview); others not
	w.Write(data)
}

// ---- the schedule

var reportWake = make(chan struct{}, 1)

func poke(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

var reportBusy sync.Mutex // one scheduled report at a time

// reportLoop runs reports when they're due, on the holder of the rules lease, until the server stops.
func (s *Server) reportLoop() {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
		case <-reportWake:
		}
		if !s.holds("rules") {
			continue
		}
		for _, rp := range s.dueReports(time.Now()) {
			reportBusy.Lock()
			s.runReport(s.ctx, rp, "schedule")
			reportBusy.Unlock()
			if s.ctx.Err() != nil {
				return
			}
		}
	}
}

// dueReports are the reports due at now: past their next time since their last scheduled run (or since they were
// made), unless that was more than reportMissed ago; those are moved on to their next time without running.
func (s *Server) dueReports(now time.Time) []*Report {
	var due []*Report
	var skip []string
	s.st.view(func(st *State) {
		for _, rp := range st.Reports {
			base := time.Unix(rp.Created, 0)
			if run := st.ReportRuns[rp.ID]; run != nil && run.By == "schedule" {
				base = time.Unix(run.T, 0)
			}
			next := rp.next(base)
			switch {
			case next.IsZero() || next.After(now):
			case now.Sub(next) > reportMissed:
				skip = append(skip, rp.ID)
			default:
				c := *rp
				due = append(due, &c)
			}
		}
	})
	if len(skip) > 0 { // too late: they wait for their next time
		s.st.update(func(st *State) error {
			for _, id := range skip {
				if st.ReportRuns == nil {
					st.ReportRuns = map[string]*ReportRun{}
				}
				st.ReportRuns[id] = &ReportRun{T: now.Unix(), By: "schedule", Result: "missed: the server wasn't running when it was due"}
			}
			return nil
		})
	}
	sort.Slice(due, func(i, j int) bool { return due[i].ID < due[j].ID })
	return due
}
