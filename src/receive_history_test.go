package unidash

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// A log module's tables from arrays are its figures, not lines from before it wrote logs: a restart keeps them, and
// counting its lines leaves them out, while unwrap reads them.
func TestRcvStatsHistoryRestart(t *testing.T) {
	dir := t.TempDir()
	m := Manifest{Logs: &LogSpec{}, Tables: map[string]TableSpec{"services": {From: "services", Columns: Columns{"service": "text", "rate": "real"}}},
		History: &HistorySpec{Key: []string{"services/service"}}}
	open := func() *Server {
		st, err := openStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		usePGForTest(t, st)
		s := newServer(t.Context(), st, map[string]*Module{"rx": {ID: "rx", Manifest: m}}, "")
		sharedForTest(t, s)
		s.openLogDB()
		s.openLogStore()
		return s
	}
	s := open()
	f := s.hub.ensure("server/rx", "rx", false)
	f.setKeep(10)
	s.hub.publish(f, []byte(`{"line":"hello"}`))
	s.hub.publish(f, []byte(`{"table":"services","services":[{"service":"shop","rate":2}]}`))
	s.hub.db.Load().flush()
	s.closeLogStore()
	s.closeLogDB()
	s.st.lock.Close()

	s = open()
	t.Cleanup(func() { s.closeLogStore(); s.closeLogDB(); s.st.lock.Close() })
	if n := count(t, s, `SELECT count(*) FROM "rx/services"`); n != 1 {
		t.Errorf("%d rows after a restart", n)
	}
	rq := &runQuery{ls: s.hub.logs.Load(), see: func(*logStream) bool { return true }, history: s.historyLines(nil), from: time.Now().Add(-time.Hour).UnixNano(), to: time.Now().Add(time.Minute).UnixNano(), limit: 100}
	q := func(query string) string {
		e, err := parseLogQL(query)
		if err != nil {
			t.Fatal(err)
		}
		res, err := rq.run(t.Context(), e)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%+v", res.Series)
	}
	if got := q(`sum(count_over_time({feed="server/rx"} [2h]))`); !strings.Contains(got, "V:1}") {
		t.Errorf("counting its lines: %s", got)
	}
	if got := q(`max_over_time({feed="server/rx"} | services_service="shop" | unwrap services_rate [2h])`); !strings.Contains(got, "V:2}") {
		t.Errorf("its figures: %s", got)
	}
}
