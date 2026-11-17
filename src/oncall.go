package unidash

// On-call (docs/oncall.md): who is reached and how (contact routes), who is on call when (schedules: layers of
// rotations, and overrides), and escalation chains that page people step by step until someone acknowledges.
// Notifications go out through notify sources (the notify module's send action) with a signed link back to UniDash,
// and buttons where the channel has them (ntfy actions, Telegram's inline keyboard).
//
// Schedules, chains and pages are maps of the State (store.go), like groups: their names are unique on the server
// and each has its organization. Contact routes are kept per user and organization. Escalation runs on the instance
// holding the "rules" lease (lease.go); a page keeps its place in its chain, so another instance carries on after a
// failover.
//
// For other parts of the server, like incidents:
//
//	id, err := s.page(org, "platform", Page{Title: "API down", Text: "…", Severity: "critical", Link: "https://…", Key: "incident:7"})
//	p := s.pageOf(id)                         // a copy, nil if it's gone: State is triggered, acknowledged or resolved;
//	                                          // AckBy, DoneBy, People (who was notified) and Log (what happened)
//	s.ackPage(id, "tony", "incident 7")       // acknowledge: escalation stops
//	s.resolvePage(id, "", "incident 7 closed") // resolve; "" for no one in particular
//
// page starts the chain's first step at once; an open page of the chain with the same Key takes the call instead
// of a new one, and its id is returned.
//
// The API, under /api/oncall:
//
//	GET    /api/oncall                                  everything the on-call page shows (oncallView)
//	GET    /api/oncall/schedules/{name}/shifts?from=&to= who's on call when (RFC 3339 times; 14 days from now by default)
//	PUT    /api/oncall/schedules/{name}                  {zone, layers: [{name, people, start, days, only: [{days, from, to}]}], overrides}
//	DELETE /api/oncall/schedules/{name}
//	POST   /api/oncall/schedules/{name}/overrides        {user, from, to}: admins and the schedule's people
//	DELETE /api/oncall/schedules/{name}/overrides/{id}
//	PUT    /api/oncall/chains/{name}                     {steps: [{schedule, users, group, wait}], repeat}
//	DELETE /api/oncall/chains/{name}
//	POST   /api/oncall/chains/{name}/page                {title, text, severity, link, key, state}: {id, state};
//	                                                     state "resolved" resolves the open page with that key
//	GET    /api/oncall/contacts/{user}                   [{source, channel, to}]: the user and admins
//	PUT    /api/oncall/contacts/{user}
//	POST   /api/oncall/contacts/{user}/test
//	POST   /api/oncall/pages/{id}/ack, …/resolve
//	GET    /api/oncall/link/{token}                      what a notification's link is for (logged in)
//	POST   /api/oncall/ack/{token}, …/resolve/{token}    by the link's own right: the link's page, ntfy's buttons
//	POST   /api/oncall/telegram                          Telegram's webhook, for its buttons

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // schedules' time zones, also where the system has no zoneinfo
)

// OnCallSchedule says who is on call when: the last layer with someone on call wins, and overrides beat them all.
type OnCallSchedule struct {
	Org       int        `json:"org,omitempty"`  // 0 = 1
	Zone      string     `json:"zone,omitempty"` // the time zone of its times, like Europe/Rome; "" = the server's
	Layers    []Layer    `json:"layers"`
	Overrides []Override `json:"overrides,omitempty"`
	Removed   []string   `json:"removed,omitempty"` // people taken out as they were deleted or left; cleared when it's saved
	Prov                 // from a provisioning file? See provision_server.go
}

// A Layer is a rotation: its people take turns of some days each, handing over at start's time of day.
type Layer struct {
	Name   string   `json:"name,omitempty"`
	People []string `json:"people"`         // user names, in turn
	Start  string   `json:"start"`          // the first hand-over, like 2026-11-16T09:00; turns count from it
	Days   int      `json:"days"`           // a turn's length: 1 daily, 7 weekly, or any number of days
	Only   []Window `json:"only,omitempty"` // on call only then; outside them, the layers below show through
}

// A Window is a time of day on some days, like quiet hours (schedule.go).
type Window struct {
	Days []string `json:"days,omitempty"` // the days it starts on; none: every day
	From string   `json:"from"`
	To   string   `json:"to"` // earlier than from: it ends the next day
}

// An Override has someone cover a span.
type Override struct {
	ID   string `json:"id"`
	User string `json:"user"`
	From string `json:"from"` // like 2026-11-20T18:00, in the schedule's zone
	To   string `json:"to"`
	By   string `json:"by,omitempty"` // who added it in the UI; "" for a provisioning file's
}

// A Chain pages people step by step until someone acknowledges.
type Chain struct {
	Org     int         `json:"org,omitempty"`
	Steps   []ChainStep `json:"steps"`
	Repeat  int         `json:"repeat,omitempty"`  // times it starts over when nobody acknowledged
	Removed []string    `json:"removed,omitempty"` // as a schedule's
	Prov
}

// A ChainStep notifies who's on call on a schedule, some users and a group's members, then waits.
type ChainStep struct {
	Schedule string   `json:"schedule,omitempty"`
	Users    []string `json:"users,omitempty"`
	Group    string   `json:"group,omitempty"`
	Wait     string   `json:"wait,omitempty"` // before the next step; default 5m
}

// A Contact is how a person is reached: a notify source's channel, at their own address on it.
type Contact struct {
	Source  string `json:"source"`            // a notify source of the organization, like "notify"
	Channel string `json:"channel,omitempty"` // which of its channels; "" = its default ones
	To      string `json:"to,omitempty"`      // the address on it: an email address, a Telegram chat, an ntfy topic…; or a channel URL of one's own
}

// A Page is an escalation chain at work for one alert.
type Page struct {
	ID       string      `json:"id"`
	Org      int         `json:"org,omitempty"`
	Chain    string      `json:"chain"`
	Key      string      `json:"key,omitempty"` // an open page with the same key takes the same alert again
	Title    string      `json:"title"`
	Text     string      `json:"text,omitempty"`
	Severity string      `json:"severity"`       // info, warning or critical
	Link     string      `json:"link,omitempty"` // more about it, like the alert's query in Explore
	State    string      `json:"state"`          // triggered, acknowledged or resolved
	Created  time.Time   `json:"created"`
	Step     int         `json:"step"`            // the chain's next step
	Round    int         `json:"round,omitempty"` // times the chain started over
	Next     time.Time   `json:"next,omitzero"`   // when that step runs; zero: no more
	AckBy    string      `json:"ackBy,omitempty"`
	AckAt    time.Time   `json:"ackAt,omitzero"`
	DoneBy   string      `json:"doneBy,omitempty"`
	DoneAt   time.Time   `json:"doneAt,omitzero"`
	People   []string    `json:"people,omitempty"` // everyone it notified; a link carries its person's place here
	Log      []PageEvent `json:"log,omitempty"`
}

type PageEvent struct {
	T    time.Time `json:"t"`
	User string    `json:"user,omitempty"`
	Text string    `json:"text"`
	OK   bool      `json:"ok,omitempty"`
}

const (
	pageLinkFor = 7 * 24 * time.Hour // how long a notification's link works
	keepPages   = 500                // pages kept; resolved ones go after OnCallSettings.KeepDays, the oldest first beyond this
	keepPageLog = 200
	escalations = 8 // pages escalated side by side
)

// OnCallSettings are the server's on-call settings (State.OnCall).
type OnCallSettings struct {
	KeepDays int `json:"keepDays,omitempty"` // days resolved pages are kept; 0 = 30
}

func (o OnCallSettings) keep() time.Duration {
	return time.Duration(cmp.Or(o.KeepDays, 30)) * 24 * time.Hour
}

func (o *OnCallSettings) check() error {
	if o.KeepDays < 0 || o.KeepDays > 3650 {
		return errors.New("resolved pages are kept 1 to 3650 days (0: 30)")
	}
	return nil
}

// oncallSend runs a notify source's send action; tests replace it.
var oncallSend = func(s *Server, ctx context.Context, feed string, args map[string]string) (string, error) {
	return s.act(ctx, feed, "send", args)
}

// ---- schedules

// rota is a schedule ready to answer who's on call.
type rota struct {
	loc    *time.Location
	layers []*rotaLayer
	over   []rotaOver
}

type rotaLayer struct {
	name   string
	people []string
	loc    *time.Location
	day0   time.Time // start's date, for counting days
	at     clock     // the hand-over's time of day
	start  time.Time
	days   int
	only   []*quiet
}

type rotaOver struct {
	user     string
	from, to time.Time
}

func zoneOf(name string) (*time.Location, error) {
	if name == "" {
		return time.Local, nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil || name == "Local" {
		return nil, fmt.Errorf("zone: %q isn't a time zone like Europe/Rome", name)
	}
	return loc, nil
}

func (sc *OnCallSchedule) compile() (*rota, error) {
	loc, err := zoneOf(sc.Zone)
	if err != nil {
		return nil, err
	}
	if len(sc.Layers) == 0 || len(sc.Layers) > 10 {
		return nil, errors.New("a schedule has 1 to 10 layers")
	}
	r := &rota{loc: loc}
	for i, l := range sc.Layers {
		what := cmp.Or(l.Name, "layer "+strconv.Itoa(i+1))
		day, c, _, err := localParts(l.Start)
		switch {
		case len(l.Name) > 100:
			return nil, fmt.Errorf("layer %d: the name is at most 100 characters", i+1)
		case len(l.People) > 100: // none is a layer with nobody, as when its last person was removed
			return nil, fmt.Errorf("%s: at most 100 people", what)
		case err != nil:
			return nil, fmt.Errorf("%s: start: %v", what, err)
		case l.Days < 1 || l.Days > 365:
			return nil, fmt.Errorf("%s: a turn is 1 to 365 days", what)
		case len(l.Only) > 14:
			return nil, fmt.Errorf("%s: at most 14 times of day", what)
		}
		rl := &rotaLayer{name: what, people: l.People, loc: loc, day0: day, at: c, start: wall(day, c, loc), days: l.Days}
		for _, w := range l.Only {
			a, err1 := clockOf(w.From)
			b, err2 := clockOf(w.To)
			if err1 != nil || err2 != nil || a == b {
				return nil, fmt.Errorf("%s: on-call hours are from and to, like 09:00 and 17:00", what)
			}
			q := &quiet{From: w.From, To: w.To, Days: w.Days}
			if err := q.check(loc); err != nil {
				return nil, fmt.Errorf("%s: %v", what, err)
			}
			rl.only = append(rl.only, q)
		}
		r.layers = append(r.layers, rl)
	}
	if len(sc.Overrides) > 200 {
		return nil, errors.New("at most 200 overrides")
	}
	for _, o := range sc.Overrides {
		from, _, err1 := whenOf(o.From, loc)
		to, _, err2 := whenOf(o.To, loc)
		if err1 != nil || err2 != nil || !to.After(from) {
			return nil, fmt.Errorf("override for %s: from and to are times like 2026-11-20T18:00, to after from", o.User)
		}
		r.over = append(r.over, rotaOver{o.User, from, to})
	}
	return r, nil
}

// begin is when turn k starts: start's time of day, k turns of days after its date (on the wall clock, so DST
// doesn't move hand-overs; one the clock skips happens when it jumps).
func (l *rotaLayer) begin(k int) time.Time {
	return wall(l.day0.AddDate(0, 0, k*l.days), l.at, l.loc)
}

// turn is the turn going on at t.
func (l *rotaLayer) turn(t time.Time) int {
	d := daysBetween(l.day0, dateOf(t.In(l.loc)))
	k := (d - mod(d, l.days)) / l.days
	if t.Before(l.begin(k)) {
		k--
	}
	return k
}

// at says who's on call at t, and why: a layer's name or "override". "" is nobody.
func (r *rota) at(t time.Time) (user, layer string) {
	for i := len(r.over) - 1; i >= 0; i-- {
		if o := r.over[i]; !t.Before(o.from) && t.Before(o.to) {
			return o.user, "override"
		}
	}
	for i := len(r.layers) - 1; i >= 0; i-- {
		l := r.layers[i]
		if t.Before(l.start) || len(l.people) == 0 || len(l.only) > 0 && !slices.ContainsFunc(l.only, func(q *quiet) bool { return q.active(t) }) {
			continue
		}
		return l.people[mod(l.turn(t), len(l.people))], l.name
	}
	return "", ""
}

// A Shift is someone on call (or nobody, User "") from a time to another.
type Shift struct {
	User  string    `json:"user"`
	From  time.Time `json:"from"`
	To    time.Time `json:"to"`
	Layer string    `json:"layer,omitempty"`
}

// shifts lists who's on call from a to b: it asks at every time anything could change, and joins what's the same.
func (r *rota) shifts(a, b time.Time) []Shift {
	pts := []time.Time{a}
	add := func(t time.Time) {
		if t.After(a) && t.Before(b) {
			pts = append(pts, t)
		}
	}
	for _, o := range r.over {
		add(o.from)
		add(o.to)
	}
	for _, l := range r.layers {
		add(l.start)
		for k := max(l.turn(maxTime(a, l.start)), 0); ; k++ {
			t := l.begin(k)
			if !t.Before(b) {
				break
			}
			add(t)
		}
		for _, q := range l.only {
			for d := dateOf(a.In(r.loc)).AddDate(0, 0, -1); !d.After(dateOf(b.In(r.loc))); d = d.AddDate(0, 0, 1) {
				add(wall(d, clock{q.from / 60, q.from % 60}, r.loc))
				add(wall(d, clock{q.to / 60, q.to % 60}, r.loc))
			}
		}
	}
	slices.SortFunc(pts, time.Time.Compare)
	pts = slices.CompactFunc(pts, time.Time.Equal)
	var out []Shift
	for _, p := range pts {
		u, layer := r.at(p)
		if n := len(out); n > 0 {
			if out[n-1].User == u && out[n-1].Layer == layer {
				continue
			}
			out[n-1].To = p
		}
		out = append(out, Shift{User: u, From: p, To: b, Layer: layer})
	}
	return out
}

func maxTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}

// nowNext is who's on call at t and who comes after them, looking up to 8 weeks ahead.
func (r *rota) nowNext(t time.Time) (now, next *Shift) {
	list := r.shifts(t, t.Add(56*24*time.Hour))
	now = &list[0]
	if i := slices.IndexFunc(list, func(s Shift) bool { return s.User != now.User }); i > 0 {
		next = &list[i]
	}
	return now, next
}

// ---- checking what's saved

var channelNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// ownSchemes are the channel types a contact route may give as a URL of its own, as the notify module knows them.
var ownSchemes = []string{"ntfy", "ntfy+http", "telegram", "discord", "slack", "gotify", "gotify+http", "matrix", "matrix+http",
	"pushover", "smtp", "smtps", "smtp+plain", "webhook", "webhook+http"}

func checkSchedule(st *State, org int, sc *OnCallSchedule) error {
	if _, err := sc.compile(); err != nil {
		return err
	}
	for _, l := range sc.Layers {
		for _, u := range l.People {
			if !memberOf(st, u, org) {
				return fmt.Errorf("%s isn't a member of this organization", u)
			}
		}
	}
	for _, o := range sc.Overrides {
		if !memberOf(st, o.User, org) {
			return fmt.Errorf("%s isn't a member of this organization", o.User)
		}
	}
	return nil
}

func memberOf(st *State, user string, org int) bool {
	u := st.Users[user]
	return u != nil && isMember(u, org)
}

func stepWait(x ChainStep) (time.Duration, error) {
	if x.Wait == "" {
		return 5 * time.Minute, nil
	}
	d, err := parseDuration(x.Wait)
	if err != nil || d < time.Minute || d > 24*time.Hour {
		return 0, fmt.Errorf("wait: %q isn't a time from 1m to 24h", x.Wait)
	}
	return d, nil
}

// check checks a chain's steps; known says whether a schedule, a group or a user (what) of that name is there.
func (c *Chain) check(known func(what, name string) bool) error {
	if len(c.Steps) == 0 || len(c.Steps) > 20 {
		return errors.New("a chain has 1 to 20 steps")
	}
	if c.Repeat < 0 || c.Repeat > 10 {
		return errors.New("a chain starts over 0 to 10 times")
	}
	for i, x := range c.Steps {
		what := "step " + strconv.Itoa(i+1)
		if x.Schedule == "" && len(x.Users) == 0 && x.Group == "" {
			return fmt.Errorf("%s: notify who's on call on a schedule, some people or a group", what)
		}
		if x.Schedule != "" && !known("schedule", x.Schedule) {
			return fmt.Errorf("%s: there's no schedule %s", what, x.Schedule)
		}
		if x.Group != "" && !known("group", x.Group) {
			return fmt.Errorf("%s: there's no group %s", what, x.Group)
		}
		if len(x.Users) > 50 {
			return fmt.Errorf("%s: at most 50 people", what)
		}
		for _, u := range x.Users {
			if !known("user", u) {
				return fmt.Errorf("%s: %s isn't a member of this organization", what, u)
			}
		}
		if _, err := stepWait(x); err != nil {
			return fmt.Errorf("%s: %v", what, err)
		}
	}
	return nil
}

func checkChain(st *State, org int, c *Chain) error {
	return c.check(func(what, name string) bool {
		switch what {
		case "schedule":
			return st.Schedules[name] != nil && orgID(st.Schedules[name].Org) == org
		case "group":
			return st.Groups[name] != nil && orgID(st.Groups[name].Org) == org
		}
		return memberOf(st, name, org)
	})
}

func (s *Server) checkContacts(st *State, org int, list []Contact) error {
	if len(list) > 10 {
		return errors.New("at most 10 contact routes")
	}
	for i, c := range list {
		what := "route " + strconv.Itoa(i+1)
		in := st.Instances[c.Source]
		if in == nil || orgID(in.Org) != org {
			return fmt.Errorf("%s: there's no source %q", what, c.Source)
		}
		if m := s.mod(in.Module); m != nil && !m.hasAction("send") {
			return fmt.Errorf("%s: %s doesn't send notifications: pick a notify source", what, c.Source)
		}
		if c.Channel != "" && !channelNameRe.MatchString(c.Channel) {
			return fmt.Errorf("%s: a channel's name is letters, digits, -, _ and .", what)
		}
		if len(c.To) > 1000 || strings.ContainsAny(c.To, " \t\r\n\x00") {
			return fmt.Errorf("%s: the address has no spaces, and is at most 1000 characters", what)
		}
		if scheme, _, ok := strings.Cut(c.To, "://"); ok && !slices.Contains(ownSchemes, scheme) {
			return fmt.Errorf("%s: unknown channel type %q", what, scheme)
		}
	}
	return nil
}

// maskTo hides a channel URL of one's own, which holds its secrets, as the browser gets it.
func maskTo(to string) string {
	if scheme, _, ok := strings.Cut(to, "://"); ok {
		return scheme + "://…"
	}
	return to
}

// groupMembers lists the members of an organization in a group.
func groupMembers(st *State, group string, org int) (out []string) {
	for _, name := range slices.Sorted(maps.Keys(st.Users)) {
		if m := membershipOf(st.Users[name], org); m != nil && slices.Contains(m.Groups, group) {
			out = append(out, name)
		}
	}
	return out
}

// stepUsers is who a chain's step notifies at now, each once.
func stepUsers(st *State, x ChainStep, org int, now time.Time) []string {
	var out []string
	if sc := st.Schedules[x.Schedule]; sc != nil && orgID(sc.Org) == org {
		if r, err := sc.compile(); err == nil {
			if u, _ := r.at(now); u != "" {
				out = append(out, u)
			}
		}
	}
	out = append(out, x.Users...)
	if x.Group != "" {
		out = append(out, groupMembers(st, x.Group, org)...)
	}
	var seen []string
	for _, u := range out {
		if st.Users[u] != nil && !slices.Contains(seen, u) {
			seen = append(seen, u)
		}
	}
	return seen
}

// ---- pages

func newPageID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func addLog(log []PageEvent, evs ...PageEvent) []PageEvent {
	out := append(slices.Clone(log), evs...)
	return out[max(0, len(out)-keepPageLog):]
}

// prunePages forgets resolved pages kept long enough, and the oldest resolved ones beyond keepPages. It says
// whether it forgot any.
func prunePages(st *State, now time.Time) bool {
	n := len(st.Pages)
	var done []*Page
	for id, p := range st.Pages {
		if p.State == "resolved" {
			if now.Sub(p.DoneAt) > st.OnCall.keep() {
				delete(st.Pages, id)
			} else {
				done = append(done, p)
			}
		}
	}
	slices.SortFunc(done, func(a, b *Page) int { return a.DoneAt.Compare(b.DoneAt) })
	for _, p := range done[:max(0, min(len(done), len(st.Pages)-keepPages))] {
		delete(st.Pages, p.ID)
	}
	return len(st.Pages) < n
}

// forgetOnCallUser takes a user out of on-call in an organization (0: all of them), as they're deleted or leave it:
// their contact routes go; they leave rotations and chains, which keep working without them and are flagged;
// overrides for them go; and pages they acknowledged escalate again from the first step, as nobody has them now.
// The caller holds the store's lock.
func forgetOnCallUser(st *State, user string, org int, now time.Time) {
	in := func(o int) bool { return org == 0 || orgID(o) == org }
	if m := st.Contacts[user]; org == 0 || len(m) == 1 && m[org] != nil {
		delete(st.Contacts, user)
	} else if m[org] != nil {
		m = maps.Clone(m)
		delete(m, org)
		st.Contacts[user] = m
	}
	not := func(u string) bool { return u == user }
	flag := func(list []string) []string {
		if slices.Contains(list, user) {
			return list
		}
		return append(slices.Clone(list), user)
	}
	for name, sc := range st.Schedules {
		named := slices.ContainsFunc(sc.Layers, func(l Layer) bool { return slices.Contains(l.People, user) })
		if !in(sc.Org) || !named && !slices.ContainsFunc(sc.Overrides, func(o Override) bool { return o.User == user }) {
			continue
		}
		c := *sc
		c.Layers = slices.Clone(sc.Layers)
		for i := range c.Layers {
			c.Layers[i].People = slices.DeleteFunc(slices.Clone(c.Layers[i].People), not)
		}
		c.Overrides = slices.DeleteFunc(slices.Clone(sc.Overrides), func(o Override) bool { return o.User == user })
		if named {
			c.Removed = flag(sc.Removed)
		}
		st.Schedules[name] = &c
	}
	for name, ch := range st.Chains {
		if !in(ch.Org) || !slices.ContainsFunc(ch.Steps, func(x ChainStep) bool { return slices.Contains(x.Users, user) }) {
			continue
		}
		c := *ch
		c.Steps = nil
		for _, x := range ch.Steps {
			x.Users = slices.DeleteFunc(slices.Clone(x.Users), not)
			if x.Schedule != "" || x.Group != "" || len(x.Users) > 0 { // a step left with nobody would only wait
				c.Steps = append(c.Steps, x)
			}
		}
		c.Removed = flag(ch.Removed)
		st.Chains[name] = &c
	}
	for id, p := range st.Pages {
		if in(p.Org) && p.State == "acknowledged" && p.AckBy == user {
			c := *p
			c.State, c.AckBy, c.AckAt, c.Step, c.Round, c.Next = "triggered", "", time.Time{}, 0, 0, now
			c.Log = addLog(p.Log, PageEvent{T: now, Text: user + ", who acknowledged it, was removed: it escalates again"})
			st.Pages[id] = &c
		}
	}
}

// forgetLeftOrgs takes a user out of on-call in each organization they were in before a change (old) and aren't
// after it (now), as when they leave one. The caller holds the store's lock.
func forgetLeftOrgs(st *State, user string, old, now *User, t time.Time) {
	for _, org := range orgIDs(st) {
		if old != nil && isMember(old, org) && !isMember(now, org) {
			forgetOnCallUser(st, user, org, t)
		}
	}
}

// dropOnCallOrg forgets a deleted organization's schedules, chains, pages (their links stop working) and contact
// routes. The caller holds the store's lock.
func dropOnCallOrg(st *State, org int) {
	in := func(o int) bool { return orgID(o) == org }
	maps.DeleteFunc(st.Schedules, func(_ string, x *OnCallSchedule) bool { return in(x.Org) })
	maps.DeleteFunc(st.Chains, func(_ string, x *Chain) bool { return in(x.Org) })
	maps.DeleteFunc(st.Pages, func(_ string, x *Page) bool { return in(x.Org) })
	for user, m := range st.Contacts {
		if m[org] != nil {
			m = maps.Clone(m)
			if delete(m, org); len(m) == 0 {
				delete(st.Contacts, user)
			} else {
				st.Contacts[user] = m
			}
		}
	}
}

// page opens a page of an organization's escalation chain, or returns the open one with the same key.
func (s *Server) page(org int, chain string, in Page) (string, error) {
	org = orgID(org)
	in.Title = clip(strings.Join(strings.Fields(in.Title), " "), 1024)
	in.Text, in.Key = clip(strings.TrimSpace(in.Text), 4096), clip(in.Key, 300)
	if in.Title == "" {
		return "", errors.New("a page needs a title")
	}
	if !slices.Contains([]string{"info", "warning", "critical"}, in.Severity) {
		in.Severity = "critical"
	}
	if !strings.HasPrefix(in.Link, "http://") && !strings.HasPrefix(in.Link, "https://") || len(in.Link) > 1024 || strings.ContainsAny(in.Link, " \t\r\n") {
		in.Link = ""
	}
	now := time.Now()
	var id string
	err := s.st.update(func(st *State) error {
		if c := st.Chains[chain]; c == nil || orgID(c.Org) != org {
			return fmt.Errorf("there's no escalation chain %s: %w", chain, errNotFound)
		}
		for _, p := range st.Pages {
			if in.Key != "" && p.Key == in.Key && p.Chain == chain && orgID(p.Org) == org && p.State != "resolved" {
				id = p.ID
				return errUnchanged
			}
		}
		p := Page{ID: newPageID(), Org: orgTag(org), Chain: chain, Key: in.Key, Title: in.Title, Text: in.Text, Severity: in.Severity,
			Link: in.Link, State: "triggered", Created: now, Next: now, Log: []PageEvent{{T: now, Text: "Opened", OK: true}}}
		if st.Pages == nil {
			st.Pages = map[string]*Page{}
		}
		st.Pages[p.ID] = &p
		prunePages(st, now) // also on a timer; here too so a burst of pages can't outgrow keepPages for long
		id = p.ID
		return nil
	})
	if err == nil {
		s.wakeOnCall()
	}
	return id, err
}

// pageOf returns a copy of a page, nil if there's none.
func (s *Server) pageOf(id string) *Page {
	var p *Page
	s.st.view(func(st *State) {
		if x := st.Pages[id]; x != nil {
			c := *x
			p = &c
		}
	})
	return p
}

func (s *Server) ackPage(id, by, via string) (string, error) { return s.settle(id, "ack", by, via) }
func (s *Server) resolvePage(id, by, via string) (string, error) {
	return s.settle(id, "resolve", by, via)
}

// settle acknowledges ("ack") or resolves ("resolve") a page, as by (a user; "" for no one, like an alert that's
// over) through via (how, for the log). It says what happened, for the answer. A person's doing goes in the audit log.
func (s *Server) settle(id, how, by, via string) (string, error) {
	if how != "ack" && how != "resolve" {
		return "", fmt.Errorf("%q isn't ack or resolve: %w", how, errNotFound)
	}
	now := time.Now()
	var msg, title string
	var org int
	changed := false
	err := s.st.update(func(st *State) error {
		p := st.Pages[id]
		if p == nil {
			return fmt.Errorf("there's no page %s: %w", id, errNotFound)
		}
		org, title = orgID(p.Org), p.Title
		switch {
		case p.State == "resolved":
			msg = "It was resolved already" + byText(p.DoneBy)
			return errUnchanged
		case how == "ack" && p.State == "acknowledged":
			msg = "It was acknowledged already" + byText(p.AckBy)
			return errUnchanged
		}
		c := *p
		if how == "ack" {
			c.State, c.AckBy, c.AckAt, msg = "acknowledged", by, now, "Acknowledged"
		} else {
			c.State, c.DoneBy, c.DoneAt, msg = "resolved", by, now, "Resolved"
		}
		text := msg
		if via != "" {
			text += " (" + via + ")"
		}
		c.Next, c.Log = time.Time{}, addLog(p.Log, PageEvent{T: now, User: by, Text: text, OK: true})
		st.Pages[id] = &c
		changed = true
		return nil
	})
	if changed && by != "" {
		s.logAudit(auditEntry{User: by, Via: via, What: msg + " page: " + clip(title, 200), Target: "page:" + id, OK: true, Org: org})
	}
	return msg, err
}

func byText(user string) string {
	if user == "" {
		return ""
	}
	return " by " + user
}

// wakeOnCall makes the escalation loop look at the pages now rather than at its next tick.
func (s *Server) wakeOnCall() {
	select {
	case s.oncallWake <- struct{}{}:
	default:
	}
}

// oncallLoop runs escalation steps when they're due, on the instance holding the rules lease.
func (s *Server) oncallLoop() {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	var pruned time.Time
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
		case <-s.oncallWake:
		}
		if !s.holds("rules") {
			continue
		}
		now := time.Now()
		s.escalate(now)
		if now.Sub(pruned) >= time.Hour { // old resolved pages go
			pruned = now
			s.st.update(func(st *State) error {
				if !prunePages(st, now) {
					return errUnchanged
				}
				return nil
			})
		}
	}
}

// escalate runs every page's step that's due at now, up to escalations of them side by side.
func (s *Server) escalate(now time.Time) {
	s.oncallMu.Lock()
	defer s.oncallMu.Unlock()
	var due []string
	s.st.view(func(st *State) {
		for id, p := range st.Pages {
			if p.State == "triggered" && !p.Next.IsZero() && !now.Before(p.Next) {
				due = append(due, id)
			}
		}
	})
	slices.Sort(due)
	slots := make(chan struct{}, escalations)
	var wg sync.WaitGroup
	for _, id := range due {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			s.escalateOne(id, now)
		})
	}
	wg.Wait()
}

// escalateOne runs a page's next step: it notifies the step's people, then saves where the chain is. It notifies
// before saving, so a step cut short by a failover runs again on the next instance rather than not at all.
func (s *Server) escalateOne(id string, now time.Time) {
	var p *Page
	var users, people []string
	var routes map[string][]Contact
	var key, note string
	var step, round int
	var wait time.Duration
	s.st.view(func(st *State) {
		if p = st.Pages[id]; p == nil || p.State != "triggered" || p.Next.IsZero() || now.Before(p.Next) {
			p = nil
			return
		}
		org := orgID(p.Org)
		c := st.Chains[p.Chain]
		if c == nil || orgID(c.Org) != org {
			note = "The escalation chain " + p.Chain + " is gone"
			return
		}
		step, round = p.Step, p.Round
		if step >= len(c.Steps) {
			if round >= c.Repeat {
				note = "Nobody acknowledged it, and the chain has no more steps"
				return
			}
			step, round = 0, round+1
		}
		x := c.Steps[step]
		wait, _ = stepWait(x)
		users = stepUsers(st, x, org, now)
		people, routes = slices.Clone(p.People), map[string][]Contact{}
		for _, u := range users {
			if !slices.Contains(people, u) {
				people = append(people, u)
			}
			routes[u] = st.Contacts[u][org]
		}
		key = st.PageKey
	})
	if p == nil {
		return
	}
	var evs []PageEvent
	if note == "" {
		label := fmt.Sprintf("Step %d", step+1)
		if round > 0 {
			label += fmt.Sprintf(", round %d", round+1)
		}
		if len(users) == 0 {
			evs = append(evs, PageEvent{T: now, Text: label + ": nobody to notify"})
		} else {
			evs = append(evs, PageEvent{T: now, Text: label + ": " + strings.Join(users, ", "), OK: true})
		}
		if key == "" && len(users) > 0 {
			key = s.makePageKey()
		}
		evs = append(evs, s.notifyPeople(p, users, people, routes, key, now)...)
	} else {
		evs = append(evs, PageEvent{T: now, Text: note})
	}
	s.st.update(func(st *State) error {
		q := st.Pages[id]
		if q == nil {
			return errUnchanged
		}
		c := *q
		c.Log = addLog(q.Log, evs...)
		if note == "" {
			c.People = people // links already sent carry their places in it
		}
		if q.State == "triggered" && q.Next.Equal(p.Next) { // nobody acknowledged it meanwhile
			if note != "" {
				c.Next = time.Time{}
			} else {
				c.Step, c.Round, c.Next = step+1, round, now.Add(wait)
			}
		}
		st.Pages[id] = &c
		return nil
	})
}

// notifyPeople notifies the step's users, side by side, each through their contact routes.
func (s *Server) notifyPeople(p *Page, users, people []string, routes map[string][]Contact, key string, now time.Time) []PageEvent {
	base := s.publicBase()
	out := make([][]PageEvent, len(users))
	var wg sync.WaitGroup
	for i, u := range users {
		wg.Go(func() {
			if len(routes[u]) == 0 {
				out[i] = []PageEvent{{T: now, User: u, Text: "has no contact routes"}}
				return
			}
			tok := signPage([]byte(key), p.ID, slices.Index(people, u), now.Add(pageLinkFor))
			text := strings.TrimSpace(p.Text + "\n" + p.Link)
			args := map[string]string{"title": p.Title, "text": strings.TrimSpace(text + "\nAcknowledge or resolve it with the link."),
				"severity": p.Severity, "link": base + "/oncall/p/" + tok, "ack": base + "/api/oncall/ack/" + tok,
				"resolve": base + "/api/oncall/resolve/" + tok}
			out[i] = s.sendTo(u, routes[u], args, now)
		})
	}
	wg.Wait()
	return slices.Concat(out...)
}

// sendTo sends a notification through each of a person's contact routes.
func (s *Server) sendTo(user string, routes []Contact, args map[string]string, now time.Time) []PageEvent {
	var out []PageEvent
	for _, c := range routes {
		a := maps.Clone(args)
		if c.Channel != "" {
			a["channels"] = c.Channel
		}
		if c.To != "" {
			a["to"] = c.To
		}
		ctx, cancel := context.WithTimeout(s.ctx, time.Minute)
		res, err := oncallSend(s, ctx, "server/"+c.Source, a)
		cancel()
		where := c.Source
		if c.Channel != "" {
			where += "/" + c.Channel
		}
		ev := PageEvent{T: now, User: user, Text: "notified through " + where, OK: err == nil}
		if res = strings.Join(strings.Fields(res), " "); err != nil {
			ev.Text = "couldn't be notified through " + where + ": " + cmp.Or(res, err.Error())
		} else if res != "" {
			ev.Text += ": " + res
		}
		ev.Text = clip(ev.Text, 400)
		out = append(out, ev)
	}
	return out
}

// publicBase is where people open the server, for links in notifications: the public address, else where the
// server's modules reach it.
func (s *Server) publicBase() string {
	var pub string
	s.st.view(func(st *State) { pub = st.Login.PublicURL })
	return strings.TrimRight(cmp.Or(pub, s.url), "/")
}

// makePageKey returns the key that signs links, made on first use; the state shares it with a cluster's instances.
func (s *Server) makePageKey() string {
	var key string
	s.st.update(func(st *State) error {
		if st.PageKey == "" {
			st.PageKey = rand.Text()
		}
		key = st.PageKey
		return nil
	})
	return key
}

// A link's token is the page's id, the person's place in its People and when it expires, signed: 26 bytes, short
// enough for Telegram's 64-byte button data.
func signPage(key []byte, id string, who int, exp time.Time) string {
	b, _ := hex.DecodeString(id)
	b = binary.BigEndian.AppendUint16(b, uint16(who))
	b = binary.BigEndian.AppendUint32(b, uint32(exp.Unix()))
	m := hmac.New(sha256.New, key)
	m.Write(b)
	return base64.RawURLEncoding.EncodeToString(append(b, m.Sum(nil)[:12]...))
}

// readToken checks a link's token: the page it's for and the person it was sent to.
func (s *Server) readToken(tok string, now time.Time) (p *Page, user string, err error) {
	b, err := base64.RawURLEncoding.DecodeString(tok)
	bad := errors.New("this link isn't valid")
	if err != nil || len(b) != 26 {
		return nil, "", bad
	}
	var key string
	s.st.view(func(st *State) { key = st.PageKey })
	m := hmac.New(sha256.New, []byte(key))
	m.Write(b[:14])
	if key == "" || !hmac.Equal(b[14:], m.Sum(nil)[:12]) {
		return nil, "", bad
	}
	if now.Unix() >= int64(binary.BigEndian.Uint32(b[10:14])) {
		return nil, "", errors.New("this link has expired: acknowledge or resolve it on the on-call page")
	}
	if p = s.pageOf(hex.EncodeToString(b[:8])); p == nil {
		return nil, "", fmt.Errorf("its page is gone: %w", errNotFound)
	}
	if who := int(binary.BigEndian.Uint16(b[8:10])); who < len(p.People) && s.isUser(p.People[who]) {
		user = p.People[who] // "" when they were removed since: the link then only works for someone logged in
	}
	return p, user, nil
}

// ---- the API

func (s *Server) oncallRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/oncall", s.loggedIn(s.getOnCall))
	mux.HandleFunc("GET /api/oncall/schedules/{name}/shifts", s.loggedIn(s.getShifts))
	mux.HandleFunc("PUT /api/oncall/schedules/{name}", s.admin(s.putSchedule))
	mux.HandleFunc("DELETE /api/oncall/schedules/{name}", s.admin(s.deleteSchedule))
	mux.HandleFunc("POST /api/oncall/schedules/{name}/overrides", s.loggedIn(s.addOverride))
	mux.HandleFunc("DELETE /api/oncall/schedules/{name}/overrides/{id}", s.loggedIn(s.deleteOverride))
	mux.HandleFunc("PUT /api/oncall/chains/{name}", s.admin(s.putChain))
	mux.HandleFunc("DELETE /api/oncall/chains/{name}", s.admin(s.deleteChain))
	mux.HandleFunc("POST /api/oncall/chains/{name}/page", s.postPage)
	mux.HandleFunc("GET /api/oncall/contacts/{user}", s.loggedIn(s.getContacts))
	mux.HandleFunc("PUT /api/oncall/contacts/{user}", s.loggedIn(s.putContacts))
	mux.HandleFunc("POST /api/oncall/contacts/{user}/test", s.loggedIn(s.testContacts))
	mux.HandleFunc("POST /api/oncall/pages/{id}/{how}", s.loggedIn(s.pageAction))
	mux.HandleFunc("GET /api/oncall/link/{token}", s.loggedIn(s.getLink))
	mux.HandleFunc("POST /api/oncall/{how}/{token}", s.linkAction)
	mux.HandleFunc("POST /api/oncall/telegram", s.telegramHook)
	mux.HandleFunc("PUT /api/oncall/settings", s.serverAdmin(s.putOnCallSettings))
}

// putOnCallSettings changes the server's on-call settings: {"keepDays": 30}.
func (s *Server) putOnCallSettings(w http.ResponseWriter, r *http.Request) {
	var in OnCallSettings
	if !readStrict(w, r, &in) {
		return
	}
	if err := in.check(); err != nil {
		httpError(w, err)
		return
	}
	s.st.update(func(st *State) error {
		st.OnCall = in
		prunePages(st, time.Now())
		return nil
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) loggedIn(h http.HandlerFunc) http.HandlerFunc {
	return s.need(func(*User) bool { return true }, h)
}

// describeOnCall says in words what an on-call request did, for the audit log (audit.go); ok is false for other
// requests. Acknowledging and resolving log themselves, with whoever did it however they came.
func describeOnCall(r *http.Request) (what, target string, ok bool) {
	v := r.PathValue
	switch r.Pattern {
	case "PUT /api/oncall/schedules/{name}":
		return "Saved on-call schedule " + v("name"), "schedule:" + v("name"), true
	case "DELETE /api/oncall/schedules/{name}":
		return "Deleted on-call schedule " + v("name"), "schedule:" + v("name"), true
	case "POST /api/oncall/schedules/{name}/overrides":
		return "Added an override to on-call schedule " + v("name"), "schedule:" + v("name"), true
	case "DELETE /api/oncall/schedules/{name}/overrides/{id}":
		return "Removed an override from on-call schedule " + v("name"), "schedule:" + v("name"), true
	case "PUT /api/oncall/chains/{name}":
		return "Saved escalation chain " + v("name"), "chain:" + v("name"), true
	case "DELETE /api/oncall/chains/{name}":
		return "Deleted escalation chain " + v("name"), "chain:" + v("name"), true
	case "POST /api/oncall/chains/{name}/page":
		return "Paged escalation chain " + v("name"), "chain:" + v("name"), true
	case "PUT /api/oncall/contacts/{user}":
		return "Changed the contact routes of " + v("user"), "user:" + v("user"), true
	case "POST /api/oncall/contacts/{user}/test":
		return "Sent a test notification to " + v("user"), "user:" + v("user"), true
	case "PUT /api/oncall/settings":
		return "Changed the on-call settings", "", true
	case "POST /api/oncall/pages/{id}/{how}", "POST /api/oncall/{how}/{token}", "POST /api/oncall/telegram":
		return "", "", true
	}
	return "", "", false
}

type scheduleView struct {
	Name string `json:"name"`
	*OnCallSchedule
	Now     *Shift `json:"now,omitempty"`
	Next    *Shift `json:"next,omitempty"`
	Problem string `json:"problem,omitempty"`
}

type chainView struct {
	Name string `json:"name"`
	*Chain
}

type sourceView struct {
	Name     string   `json:"name"`
	Channels []string `json:"channels"`
}

// getOnCall is what the on-call page and widget show: schedules with who's on call now and next, chains, open pages
// and those resolved in the last week, the organization's people (with whether they can be reached), groups and
// notify sources.
func (s *Server) getOnCall(w http.ResponseWriter, r *http.Request) {
	name, u := s.who(r)
	org, now := u.inOrg(), time.Now()
	out := struct {
		Me        string           `json:"me"`
		Settings  *OnCallSettings  `json:"settings,omitempty"` // for server admins
		CanEdit   bool             `json:"canEdit"`
		CanPage   bool             `json:"canPage"`
		Schedules []scheduleView   `json:"schedules"`
		Chains    []chainView      `json:"chains"`
		Pages     []*Page          `json:"pages"`
		People    []map[string]any `json:"people"`
		Groups    []string         `json:"groups"`
		Sources   []sourceView     `json:"sources"`
	}{Me: name, CanEdit: u.Admin, CanPage: s.mayPage(r), Schedules: []scheduleView{}, Chains: []chainView{}, Pages: []*Page{},
		People: []map[string]any{}, Groups: []string{}, Sources: []sourceView{}}
	s.st.view(func(st *State) {
		if u.isServerAdmin() {
			set := st.OnCall
			set.KeepDays = cmp.Or(set.KeepDays, 30)
			out.Settings = &set
		}
		for _, n := range slices.Sorted(maps.Keys(st.Schedules)) {
			if sc := st.Schedules[n]; orgID(sc.Org) == org {
				v := scheduleView{Name: n, OnCallSchedule: sc}
				if rt, err := sc.compile(); err != nil {
					v.Problem = err.Error()
				} else {
					v.Now, v.Next = rt.nowNext(now)
				}
				out.Schedules = append(out.Schedules, v)
			}
		}
		for _, n := range slices.Sorted(maps.Keys(st.Chains)) {
			if c := st.Chains[n]; orgID(c.Org) == org {
				out.Chains = append(out.Chains, chainView{n, c})
			}
		}
		for _, p := range st.Pages {
			if orgID(p.Org) == org && (p.State != "resolved" || now.Sub(p.DoneAt) < 7*24*time.Hour) {
				out.Pages = append(out.Pages, p)
			}
		}
		for _, n := range slices.Sorted(maps.Keys(st.Users)) {
			if isMember(st.Users[n], org) {
				out.People = append(out.People, map[string]any{"name": n, "reachable": len(st.Contacts[n][org]) > 0})
			}
		}
		for _, n := range slices.Sorted(maps.Keys(st.Groups)) {
			if orgID(st.Groups[n].Org) == org {
				out.Groups = append(out.Groups, n)
			}
		}
		for _, n := range slices.Sorted(maps.Keys(st.Instances)) {
			if in := st.Instances[n]; orgID(in.Org) == org && s.mod(in.Module) != nil && s.mod(in.Module).hasAction("send") {
				out.Sources = append(out.Sources, sourceView{Name: n})
			}
		}
	})
	for i := range out.Sources { // outside the store's lock: feeds have locks of their own
		out.Sources[i].Channels = s.notifyChannels(org, out.Sources[i].Name)
	}
	slices.SortFunc(out.Pages, func(a, b *Page) int { return b.Created.Compare(a.Created) })
	out.Pages = out.Pages[:min(len(out.Pages), 100)]
	writeJSON(w, out)
}

// notifyChannels are a notify source's channels' names, from its last message (which never has their URLs).
func (s *Server) notifyChannels(org int, source string) []string {
	out := []string{}
	f := s.hub.lookupIn(org, "server/"+source)
	if f == nil {
		return out
	}
	f.mu.Lock()
	var last []byte
	if n := len(f.msgs); n > 0 {
		last = slices.Clone(f.payload(f.msgs[n-1]))
	}
	f.mu.Unlock()
	var m struct{ Channels []struct{ Name string } }
	json.Unmarshal(last, &m)
	for _, c := range m.Channels {
		out = append(out, c.Name)
	}
	return out
}

func (s *Server) getShifts(w http.ResponseWriter, r *http.Request) {
	_, u := s.who(r)
	now := time.Now()
	from, to := now, now.Add(14*24*time.Hour)
	for k, t := range map[string]*time.Time{"from": &from, "to": &to} {
		if q := r.URL.Query().Get(k); q != "" {
			x, err := time.Parse(time.RFC3339, q)
			if err != nil {
				http.Error(w, k+": give a time like 2026-11-16T09:00:00Z", http.StatusBadRequest)
				return
			}
			*t = x
		}
	}
	if !to.After(from) || to.Sub(from) > 92*24*time.Hour {
		http.Error(w, "to is after from, at most 92 days", http.StatusBadRequest)
		return
	}
	var sc *OnCallSchedule
	s.st.view(func(st *State) { sc = st.Schedules[r.PathValue("name")] })
	if sc == nil || orgID(sc.Org) != u.inOrg() {
		http.NotFound(w, r)
		return
	}
	rt, err := sc.compile()
	if err != nil {
		httpError(w, err)
		return
	}
	writeJSON(w, rt.shifts(from, to))
}

// readStrict reads a JSON body, refusing unknown keys.
func readStrict(w http.ResponseWriter, r *http.Request, v any) bool {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err == nil {
		err = strictDecode(b, v)
	}
	if err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func (s *Server) putSchedule(w http.ResponseWriter, r *http.Request) {
	name, org := r.PathValue("name"), orgID(s.orgOf(r))
	var sc OnCallSchedule
	if !nameRe.MatchString(name) {
		http.Error(w, "a schedule's name is lowercase letters, digits and dashes", http.StatusBadRequest)
		return
	}
	if !readStrict(w, r, &sc) {
		return
	}
	sc.Org, sc.Prov, sc.Removed = orgTag(org), Prov{}, nil
	who, _ := s.who(r)
	for i := range sc.Overrides {
		sc.Overrides[i].ID = cmp.Or(sc.Overrides[i].ID, newPageID())
		sc.Overrides[i].By = cmp.Or(sc.Overrides[i].By, who)
	}
	err := s.st.update(func(st *State) error {
		if old := st.Schedules[name]; old != nil && orgID(old.Org) != org {
			return errNameTaken
		} else if old != nil {
			if err := old.locked(); err != nil {
				return err
			}
		}
		if err := checkSchedule(st, org, &sc); err != nil {
			return err
		}
		if st.Schedules == nil {
			st.Schedules = map[string]*OnCallSchedule{}
		}
		st.Schedules[name] = &sc
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteSchedule(w http.ResponseWriter, r *http.Request) {
	name, org := r.PathValue("name"), orgID(s.orgOf(r))
	err := s.st.update(func(st *State) error {
		sc := st.Schedules[name]
		if sc == nil || orgID(sc.Org) != org {
			return fmt.Errorf("there's no schedule %s: %w", name, errNotFound)
		}
		if err := sc.locked(); err != nil {
			return err
		}
		for _, n := range slices.Sorted(maps.Keys(st.Chains)) {
			if slices.ContainsFunc(st.Chains[n].Steps, func(x ChainStep) bool { return x.Schedule == name }) {
				return fmt.Errorf("escalation chain %s uses it", n)
			}
		}
		delete(st.Schedules, name)
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// mayOverride says whether a user may change a schedule's overrides: its organization's admins and its people.
func mayOverride(u *User, name string, sc *OnCallSchedule) bool {
	return u.Admin || slices.ContainsFunc(sc.Layers, func(l Layer) bool { return slices.Contains(l.People, name) })
}

// changeOverrides runs fn on a copy of a schedule's overrides, if the request may change them, and saves them.
func (s *Server) changeOverrides(w http.ResponseWriter, r *http.Request, fn func(st *State, org int, list []Override) ([]Override, error)) {
	who, u := s.who(r)
	name, org := r.PathValue("name"), u.inOrg()
	err := s.st.update(func(st *State) error {
		sc := st.Schedules[name]
		if sc == nil || orgID(sc.Org) != org {
			return fmt.Errorf("there's no schedule %s: %w", name, errNotFound)
		}
		if !mayOverride(u, who, sc) {
			return errForbidden
		}
		list, err := fn(st, org, slices.Clone(sc.Overrides))
		if err != nil {
			return err
		}
		now := time.Now()
		loc, err := zoneOf(sc.Zone)
		if err != nil {
			return err
		}
		list = slices.DeleteFunc(list, func(o Override) bool { // those over for a month go
			to, _, err := whenOf(o.To, loc)
			return err == nil && now.Sub(to) > 30*24*time.Hour
		})
		c := *sc
		c.Overrides = list
		if err := checkSchedule(st, org, &c); err != nil {
			return err
		}
		st.Schedules[name] = &c
		return nil
	})
	switch {
	case errors.Is(err, errForbidden):
		http.Error(w, "only admins and the schedule's people change its overrides", http.StatusForbidden)
	case err != nil:
		httpError(w, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) addOverride(w http.ResponseWriter, r *http.Request) {
	var o Override
	if !readStrict(w, r, &o) {
		return
	}
	who, _ := s.who(r)
	o.ID, o.By = newPageID(), who
	s.changeOverrides(w, r, func(_ *State, _ int, list []Override) ([]Override, error) { return append(list, o), nil })
}

func (s *Server) deleteOverride(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.changeOverrides(w, r, func(_ *State, _ int, list []Override) ([]Override, error) {
		n := len(list)
		if list = slices.DeleteFunc(list, func(o Override) bool { return o.ID == id }); len(list) == n {
			return nil, fmt.Errorf("there's no override %s: %w", id, errNotFound)
		}
		return list, nil
	})
}

func (s *Server) putChain(w http.ResponseWriter, r *http.Request) {
	name, org := r.PathValue("name"), orgID(s.orgOf(r))
	var c Chain
	if !nameRe.MatchString(name) {
		http.Error(w, "a chain's name is lowercase letters, digits and dashes", http.StatusBadRequest)
		return
	}
	if !readStrict(w, r, &c) {
		return
	}
	c.Org, c.Prov, c.Removed = orgTag(org), Prov{}, nil
	err := s.st.update(func(st *State) error {
		if old := st.Chains[name]; old != nil && orgID(old.Org) != org {
			return errNameTaken
		} else if old != nil {
			if err := old.locked(); err != nil {
				return err
			}
		}
		if err := checkChain(st, org, &c); err != nil {
			return err
		}
		if st.Chains == nil {
			st.Chains = map[string]*Chain{}
		}
		st.Chains[name] = &c
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteChain(w http.ResponseWriter, r *http.Request) {
	name, org := r.PathValue("name"), orgID(s.orgOf(r))
	err := s.st.update(func(st *State) error {
		c := st.Chains[name]
		if c == nil || orgID(c.Org) != org {
			return fmt.Errorf("there's no escalation chain %s: %w", name, errNotFound)
		}
		if err := c.locked(); err != nil {
			return err
		}
		delete(st.Chains, name) // its open pages end at their next step
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// mayPage says whether a request may page an escalation chain: the server's own modules (a source without Runs as),
// and users who may run oncall/page (admins, and those given it under Users).
func (s *Server) mayPage(r *http.Request) bool {
	if internal, _ := s.bearer(r); internal {
		return true
	}
	_, u := s.who(r)
	return u.canRun("oncall", "page")
}

// postPage pages a chain: {title, text, severity, link, key}; with "state": "resolved" (and the key) it resolves the
// open page of that key instead, as the scheduler's routes do when an alert is over.
func (s *Server) postPage(w http.ResponseWriter, r *http.Request) {
	if !s.mayPage(r) {
		http.Error(w, "not allowed to page", http.StatusForbidden)
		return
	}
	var in struct{ Title, Text, Severity, Link, Key, State string }
	if !readJSON(w, r, &in) {
		return
	}
	org, chain := orgID(s.orgOf(r)), r.PathValue("name")
	if in.State == "resolved" {
		id := ""
		s.st.view(func(st *State) {
			for _, p := range st.Pages {
				if in.Key != "" && p.Key == in.Key && p.Chain == chain && orgID(p.Org) == org && p.State != "resolved" {
					id = p.ID
				}
			}
		})
		if id != "" {
			s.resolvePage(id, "", "the alert is over")
		}
		writeJSON(w, map[string]string{"id": id, "state": "resolved"})
		return
	}
	id, err := s.page(org, chain, Page{Title: in.Title, Text: in.Text, Severity: in.Severity, Link: in.Link, Key: in.Key})
	if err != nil {
		httpError(w, err)
		return
	}
	writeJSON(w, map[string]string{"id": id, "state": s.pageOf(id).State})
}

// contactsOf checks that the request may see or change a user's contact routes: the user and admins.
func (s *Server) contactsOf(w http.ResponseWriter, r *http.Request) (user string, org int, ok bool) {
	who, u := s.who(r)
	user, org = r.PathValue("user"), u.inOrg()
	if user != who && !u.Admin {
		http.Error(w, "only admins see others' contact routes", http.StatusForbidden)
		return "", 0, false
	}
	var member bool
	s.st.view(func(st *State) { member = memberOf(st, user, org) })
	if !member {
		http.NotFound(w, r)
		return "", 0, false
	}
	return user, org, true
}

func (s *Server) getContacts(w http.ResponseWriter, r *http.Request) {
	user, org, ok := s.contactsOf(w, r)
	if !ok {
		return
	}
	var list []Contact
	s.st.view(func(st *State) { list = st.Contacts[user][org] })
	list = append([]Contact{}, list...)
	for i := range list {
		list[i].To = maskTo(list[i].To)
	}
	writeJSON(w, list)
}

func (s *Server) putContacts(w http.ResponseWriter, r *http.Request) {
	user, org, ok := s.contactsOf(w, r)
	if !ok {
		return
	}
	var list []Contact
	if !readStrict(w, r, &list) {
		return
	}
	err := s.st.update(func(st *State) error {
		old := st.Contacts[user][org]
		for i := range list { // a masked channel of one's own keeps what it was
			if i < len(old) && list[i].To == maskTo(old[i].To) {
				list[i].To = old[i].To
			}
		}
		if err := s.checkContacts(st, org, list); err != nil {
			return err
		}
		m := maps.Clone(st.Contacts[user])
		if m == nil {
			m = map[int][]Contact{}
		}
		if m[org] = list; len(list) == 0 {
			delete(m, org)
		}
		if st.Contacts == nil {
			st.Contacts = map[string]map[int][]Contact{}
		}
		if st.Contacts[user] = m; len(m) == 0 {
			delete(st.Contacts, user)
		}
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// testContacts sends a test notification through each of a user's contact routes, and says how each went.
func (s *Server) testContacts(w http.ResponseWriter, r *http.Request) {
	user, org, ok := s.contactsOf(w, r)
	if !ok {
		return
	}
	var list []Contact
	s.st.view(func(st *State) { list = st.Contacts[user][org] })
	if len(list) == 0 {
		http.Error(w, user+" has no contact routes yet", http.StatusBadRequest)
		return
	}
	base := s.publicBase()
	evs := s.sendTo(user, list, map[string]string{"title": "UniDash on-call test", "text": "If you can read this, UniDash can page " + user + " this way.",
		"severity": "info", "link": base + "/oncall"}, time.Now())
	writeJSON(w, evs)
}

func (s *Server) pageAction(w http.ResponseWriter, r *http.Request) {
	who, u := s.who(r)
	p := s.pageOf(r.PathValue("id"))
	if p == nil || orgID(p.Org) != u.inOrg() {
		http.NotFound(w, r)
		return
	}
	msg, err := s.settle(p.ID, r.PathValue("how"), who, "the on-call page")
	if err != nil {
		httpError(w, err)
		return
	}
	io.WriteString(w, msg)
}

// getLink is what a notification's link shows, once logged in: the page and who it was sent to.
func (s *Server) getLink(w http.ResponseWriter, r *http.Request) {
	p, user, err := s.readToken(r.PathValue("token"), time.Now())
	if err != nil {
		httpError(w, err)
		return
	}
	writeJSON(w, map[string]any{"page": p, "for": user})
}

// linkAction acknowledges or resolves by a link's own right: as whoever is logged in, else as the person it was sent
// to (ntfy's buttons send no login).
func (s *Server) linkAction(w http.ResponseWriter, r *http.Request) {
	p, user, err := s.readToken(r.PathValue("token"), time.Now())
	if err != nil {
		httpError(w, err)
		return
	}
	via := "a button in the notification"
	if who, u := s.who(r); u != nil && u.inOrg() == orgID(p.Org) { // someone logged in elsewhere acts by the link's own right
		user, via = who, "the link in the notification"
	} else if user == "" {
		http.Error(w, "the person this was sent to isn't a user any more: log in to do it", http.StatusForbidden)
		return
	}
	msg, err := s.settle(p.ID, r.PathValue("how"), user, via)
	if err != nil {
		httpError(w, err)
		return
	}
	io.WriteString(w, msg)
}

// telegramHook takes Telegram's updates once the bot's webhook points here: a press of a button the notify module
// put under a message (callback data "ack:<token>" or "resolve:<token>") acknowledges or resolves, as the person the
// message was sent to, and Telegram shows the answer. Anything else is ignored.
func (s *Server) telegramHook(w http.ResponseWriter, r *http.Request) {
	var in struct {
		CallbackQuery *struct {
			ID   string `json:"id"`
			Data string `json:"data"`
			From struct {
				Username  string `json:"username"`
				FirstName string `json:"first_name"`
			} `json:"from"`
		} `json:"callback_query"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	q := in.CallbackQuery
	if q == nil {
		return
	}
	how, tok, _ := strings.Cut(q.Data, ":")
	msg := "That button isn't UniDash's"
	if how == "ack" || how == "resolve" {
		p, user, err := s.readToken(tok, time.Now())
		if err == nil && user == "" {
			err = errors.New("the person this was sent to isn't a user any more")
		}
		if err == nil {
			from := q.From.FirstName
			if q.From.Username != "" {
				from = "@" + q.From.Username
			}
			msg, err = s.settle(p.ID, how, user, clip("Telegram, "+from, 100))
		}
		if err != nil {
			msg = err.Error()
		}
	}
	var b bytes.Buffer
	json.NewEncoder(&b).Encode(map[string]string{"method": "answerCallbackQuery", "callback_query_id": q.ID, "text": clip(msg, 200)})
	w.Header().Set("Content-Type", "application/json")
	w.Write(b.Bytes())
}
