package unidash

// The availability log records when the server and each agent went up or down: the availability
// table of the log database, one row per change.

import (
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type availEvent struct {
	T    int64  `json:"t"`
	Who  string `json:"who"` // "server" or an agent's name
	Up   bool   `json:"up"`
	Note string `json:"note"`
}

var availMu sync.Mutex // makes record's check and insert one step

// availQuery returns the events matching where (with args), in the order the query asks for.
func (s *Server) availQuery(query string, args ...any) []availEvent {
	out := []availEvent{}
	db := s.hub.db.Load()
	if db == nil {
		return out
	}
	rows, err := db.sql.Query("SELECT t, who, up, note FROM _availability "+query, args...)
	if err != nil {
		log.Printf("availability log: %v", err)
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var e availEvent
		if rows.Scan(&e.T, &e.Who, &e.Up, &e.Note) == nil {
			out = append(out, e)
		}
	}
	return out
}

// availEvents returns up to limit events, newest first: one machine's, or everyone's for who "".
func (s *Server) availEvents(who string, limit int) []availEvent {
	return s.availQuery("WHERE ?1 = '' OR who = ?1 ORDER BY rowid DESC LIMIT ?2", who, limit)
}

// lastAvail returns each machine's last recorded event.
func (s *Server) lastAvail() map[string]availEvent {
	last := map[string]availEvent{}
	for _, e := range s.availQuery("WHERE rowid IN (SELECT max(rowid) FROM _availability GROUP BY who)") {
		last[e.Who] = e
	}
	return last
}

// record adds an event unless the machine's last recorded state is already the same.
func (s *Server) record(t int64, who string, up bool, note string) {
	availMu.Lock()
	defer availMu.Unlock()
	db := s.hub.db.Load()
	if db == nil {
		return
	}
	if last := s.availQuery("WHERE who = ? ORDER BY rowid DESC LIMIT 1", who); len(last) > 0 && last[0].Up == up {
		return
	}
	if _, err := db.sql.Exec("INSERT INTO _availability (t, who, up, note) VALUES (?, ?, ?, ?)", t, who, up, note); err != nil {
		log.Printf("availability log: %v", err)
	}
}

func (s *Server) heartbeatPath() string { return filepath.Join(s.st.dir, "heartbeat") }

// lastHeartbeat is the last time the server was known to be running.
func (s *Server) lastHeartbeat() int64 {
	if b, err := os.ReadFile(s.heartbeatPath()); err == nil {
		if t, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil {
			return t
		}
	}
	if fi, err := os.Stat(s.heartbeatPath()); err == nil {
		return fi.ModTime().Unix()
	}
	return time.Now().Unix()
}

func (s *Server) availabilityStart() {
	last := s.lastAvail()
	if last["server"].Up { // no clean stop was recorded
		t := s.lastHeartbeat()
		for _, e := range last {
			t = max(t, e.T) // never before something that was recorded
		}
		s.record(t, "server", false, "stopped unexpectedly (crash or power loss)")
		for _, who := range slices.Sorted(maps.Keys(last)) {
			if who != "server" && last[who].Up {
				s.record(t, who, false, "unknown while the server was off")
			}
		}
	}
	s.record(time.Now().Unix(), "server", true, "")
	beat := func() {
		if err := writeAtomic(s.heartbeatPath(), strconv.AppendInt(nil, time.Now().Unix(), 10)); err != nil {
			log.Printf("heartbeat: %v", err)
		}
	}
	beat()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		tick := time.NewTicker(30 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-tick.C:
				beat()
			}
		}
	}()
}

func (s *Server) availabilityStop(note string) {
	s.mu.Lock()
	names := slices.Sorted(maps.Keys(s.agents))
	s.mu.Unlock()
	now := time.Now().Unix()
	for _, name := range names {
		s.record(now, name, false, "server stopped")
	}
	s.record(now, "server", false, note)
}

func (s *Server) agentUp(c *agentConn) { s.record(time.Now().Unix(), c.name, true, "") }

func (s *Server) agentDown(c *agentConn) {
	note := "connection lost"
	switch {
	case c.bye.Load() != nil:
		note = byeNotes[*c.bye.Load()]
	case s.ctx.Err() != nil: // connections end as the server stops, possibly before availabilityStop runs
		note = "server stopped"
	}
	s.record(time.Now().Unix(), c.name, false, note)
}

func (s *Server) getAvailability(w http.ResponseWriter, r *http.Request) {
	who := r.URL.Query().Get("who")
	limit, ok := queryLimit(w, r)
	if !ok {
		return
	}
	type machine struct {
		Who   string `json:"who"`
		Up    bool   `json:"up"`
		Since int64  `json:"since"`
		Note  string `json:"note"`
	}
	events, last := s.allAvail(r.Context(), who, limit) // with the other instances' in a cluster (cluster_history.go)
	machines := []machine{{Who: "server", Up: true, Since: last["server"].T}}
	var names []string
	org := s.orgOf(r)
	s.st.view(func(st *State) {
		for n, a := range st.Agents {
			if sameOrg(org, orgID(a.Org)) { // its organization's agents (orgs.go)
				names = append(names, n)
			}
		}
	})
	slices.Sort(names)
	events = slices.DeleteFunc(events, func(e availEvent) bool { return e.Who != "server" && !sameOrg(org, s.feedOrg(e.Who+"/agent")) })
	s.mu.Lock()
	for _, name := range names {
		_, up := s.agents[name]
		up = up || s.cluster != nil && last[name].Up // connected to another instance
		machines = append(machines, machine{name, up, last[name].T, last[name].Note})
	}
	s.mu.Unlock()

	writeJSON(w, map[string]any{"machines": machines, "events": events})
}

// byeNotes are the availability notes for an agent's reasons to leave. "" is an older agent's goodbye.
var byeNotes = map[string]string{"shutdown": "machine shut down", "reboot": "machine rebooting", "restart": "agent restarting",
	"stop": "agent stopped", "": "shut down"}

// agentBye records why the agent is leaving, for the availability log when its connection ends.
func (s *Server) agentBye(w http.ResponseWriter, r *http.Request) {
	_, name := s.bearer(r)
	if name == "" {
		http.Error(w, "unknown agent token", http.StatusUnauthorized)
		return
	}
	var in struct{ Reason string }
	if r.ContentLength != 0 && !readJSON(w, r, &in) {
		return
	}
	if _, ok := byeNotes[in.Reason]; !ok {
		in.Reason = "stop"
	}
	s.mu.Lock()
	if c := s.agents[name]; c != nil {
		c.bye.Store(&in.Reason)
	}
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}
