package unidash

import (
	"fmt"
	"testing"
	"time"
)

// TestBackfill: a module declaring backfill saves past points at their own times, once each, without them becoming its
// latest message; a module that doesn't is left alone.
func TestBackfill(t *testing.T) {
	s := newTestServer(t)
	s.setModules(map[string]*Module{"solar": {Manifest: Manifest{Backfill: true, Table: Columns{"power": "real"}}},
		"other": {Manifest: Manifest{Table: Columns{"power": "real"}}}}, nil)
	s.openLogDB()
	define(t, s, "solar", Manifest{Table: Columns{"power": "real"}})
	define(t, s, "other", Manifest{Table: Columns{"power": "real"}})
	f, g := s.hub.ensure("server/solar", "solar", false), s.hub.ensure("server/other", "other", false)
	day := time.Now().Add(-400 * 24 * time.Hour).Truncate(time.Hour)
	msg := []byte(fmt.Sprintf(`{"backfill": [{"ts": %q, "power": 100}, {"ts": %d, "power": 200}, {"ts": %d, "power": 999},
		{"power": 5}, {"ts": %q, "power": 7}]}`, day.Format(time.RFC3339), day.Add(5*time.Minute).Unix(), day.Add(5*time.Minute).Unix(),
		time.Now().Add(time.Hour).Format(time.RFC3339))) // the third repeats the second's time; no time; the future
	s.hub.publish(f, msg)
	s.hub.publish(f, msg) // again: nothing new
	s.hub.publish(g, msg) // not declared: an ordinary message
	s.hub.db.Load().flush()
	if n := count(t, s, "SELECT count(*) FROM solar"); n != 2 {
		t.Errorf("%d rows saved, want 2", n)
	}
	if n := count(t, s, "SELECT count(*) FROM solar WHERE t = ? AND power = 100", day.UnixNano()); n != 1 {
		t.Errorf("the first point isn't at its own time")
	}
	if got := kept(s, "server/solar"); got != "" {
		t.Errorf("past points became the latest messages: %s", got)
	}
	s.closeLogDB()
}
