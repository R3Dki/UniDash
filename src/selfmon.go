package unidash

import (
	"encoding/json"
	"runtime"
	"time"
)

// The server watches itself: every 10 seconds the built-in feed server/unidash says how the log
// store is doing (lines in, how far behind writing is, memory, disk, and with object storage
// uploads, failures and cache hits in those 10 seconds) and how much memory the server uses.
// With tail sampling (tailsample.go), it says too how many traces were kept and dropped and spans dropped in
// those 10 seconds, and how many spans wait to be decided.
// It's saved like any module's data, so it can be charted and alerted on.

const selfModule = "unidash"

var selfManifest = Manifest{Name: "UniDash", Description: "The server itself: its log store, memory and queries.", Keep: 1,
	Size: [2]int{4, 3}, Interval: 10, Capabilities: []string{"read"},
	Table: Columns{"logs.lines": "int", "logs.rate": "real", "logs.streams": "int", "logs.memory": "int", "logs.behind": "int",
		"logs.store": "int", "logs.chunks": "int", "logs.queries": "int", "logs.queryMs": "real", "memory": "int", "goroutines": "int",
		"logs.uploads": "int", "logs.uploadBytes": "int", "logs.uploadErrors": "int", "logs.cacheHits": "int", "logs.cacheMisses": "int", "logs.fetchBytes": "int",
		"traces.kept": "int", "traces.dropped": "int", "traces.spansWaiting": "int", "traces.spansDropped": "int"}}

func init() {
	if err := selfManifest.check(selfModule); err != nil {
		panic(err)
	}
}

// selfLoop publishes the server's own numbers until the server stops.
func (s *Server) selfLoop() {
	f := s.hub.ensure("server/"+selfModule, selfModule, false)
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	var lastLines, lastQueries, lastMs int64
	var lastTail map[string]int64
	last := time.Now()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
		}
		var mem runtime.MemStats
		runtime.ReadMemStats(&mem)
		msg := map[string]any{"memory": mem.HeapAlloc, "goroutines": runtime.NumGoroutine()}
		if ls := s.hub.logs.Load(); ls != nil {
			lines, queries, ms := ls.appended.Load(), ls.queries.Load(), ls.queryMs.Load()
			ls.mu.Lock()
			st := map[string]any{"lines": lines, "streams": len(ls.byID), "memory": ls.memory, "behind": ls.nextSeq - ls.committed.Load()}
			ls.mu.Unlock()
			st["rate"] = float64(lines-lastLines) / time.Since(last).Seconds()
			var chunks int64
			ls.sql.QueryRow("SELECT count(*) FROM chunks").Scan(&chunks)
			st["chunks"], st["store"], st["queries"] = chunks, ls.used(), queries-lastQueries
			if n := queries - lastQueries; n > 0 {
				st["queryMs"] = float64(ms-lastMs) / float64(n)
			}
			lastLines, lastQueries, lastMs = lines, queries, ms
			ls.bucketStats(st)
			msg["logs"] = st
			if ls.sampler != nil {
				c := ls.sampler.counts()
				msg["traces"] = map[string]int64{"kept": c["kept"] - lastTail["kept"], "dropped": c["dropped"] - lastTail["dropped"],
					"spansWaiting": c["spansWaiting"], "spansDropped": c["spansDropped"] - lastTail["spansDropped"]}
				lastTail = c
			}
		}
		last = time.Now()
		b, _ := json.Marshal(msg)
		s.hub.publish(f, b)
	}
}
