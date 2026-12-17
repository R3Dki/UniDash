package unidash

// Backfill: a module that declares "backfill": true may print past points, {"backfill": [{"ts": …, …}, …]}, like
// readings a cloud kept that the module fetches on request. Each point is saved to the module's history at its own
// time, as a message printed then would have been; viewers don't get them live and they aren't kept as recent
// messages, so a year of points doesn't push the latest reading out. Charts show them once they load that range.

import (
	"bytes"
	"encoding/json"
	"time"
)

// maxBackfill is the most points one message may carry; the rest are left out (a module sends a long range in parts).
const maxBackfill = 5000

// publishBackfill saves msg's past points if it's a backfill message of a module that may send them, and says whether
// it was one. Points without a time, in the future, or at a time the feed already has a row for are left out, so
// asking for a range twice doesn't count its points twice.
// shortcut: only rows not yet compressed are checked for a repeat; points sent again after compression are averaged
// in again (their value is unchanged, their count goes up). Fine while modules remember what they sent.
func (s *Server) publishBackfill(f *feed, msg []byte) bool {
	points, ok := backfillPoints(s.manifest(f.module), msg)
	if !ok {
		return false
	}
	db := s.hub.db.Load()
	if db == nil || s.hub.unsaved(f) {
		return true
	}
	db.flush() // the points of the part before are written, so a repeat of them is seen
	now, seen := time.Now().UnixNano(), map[int64]bool{}
	var errs []error
	for _, raw := range points {
		when, ok := pointTime(raw)
		if !ok || when > now+int64(time.Minute) || seen[when] || db.hasRow(f, when) {
			continue
		}
		seen[when] = true
		if err := db.append(f, raw, when); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		s.hub.saved(f, errs[0])
	}
	return true
}

// backfillPoints is msg's past points, at most maxBackfill, if it's a backfill message of a module (m) that may send
// them.
func backfillPoints(m *Manifest, msg []byte) ([]json.RawMessage, bool) {
	if m == nil || !m.Backfill || !bytes.Contains(msg, []byte(`"backfill"`)) {
		return nil, false
	}
	var b struct {
		Backfill []json.RawMessage `json:"backfill"`
	}
	if json.Unmarshal(msg, &b) != nil || b.Backfill == nil {
		return nil, false
	}
	return b.Backfill[:min(len(b.Backfill), maxBackfill)], true
}

// pointTime is when a past point was, from its ts, time or t (Unix ns).
func pointTime(raw json.RawMessage) (int64, bool) {
	var p map[string]any
	if json.Unmarshal(raw, &p) != nil || p == nil {
		return 0, false
	}
	return parseLogTime(cmpAny(p["ts"], p["time"], p["t"]))
}

// cmpAny is the first of vs that isn't nil.
func cmpAny(vs ...any) any {
	for _, v := range vs {
		if v != nil {
			return v
		}
	}
	return nil
}

// hasRow says whether f's main history table already has a row at when (Unix ns).
func (db *logDB) hasRow(f *feed, when int64) bool {
	db.tmu.RLock()
	td := db.tables[f.module][""]
	db.tmu.RUnlock()
	if td == nil {
		return false
	}
	var one int
	return db.hist.QueryRow(db.hist.q("SELECT 1 FROM "+td.table+" WHERE feed = ? AND t = ? LIMIT 1"), f.id, when).Scan(&one) == nil
}
