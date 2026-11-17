package main

// report.go: results.json as Markdown tables, for docs/benchmarks.md.

import (
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func reportCmd(args []string) {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	home, _ := os.UserHomeDir()
	work := fs.String("work", filepath.Join(home, ".cache", "unidash-bench"), "the run's folder")
	full := fs.Bool("full", false, "the long run's results (results.json) instead of the quick run's (quick.json)")
	fs.Parse(args)
	res := loadResults(resultsPath(*work, *full))
	keys := make([]string, 0, len(res))
	for k := range res {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	byClass := map[string][]*Result{}
	var cls []string
	for _, k := range keys {
		r := res[k]
		c := strings.TrimPrefix(k, r.Target+"/")
		if byClass[c] == nil {
			cls = append(cls, c)
		}
		byClass[c] = append(byClass[c], r)
	}
	slices.Sort(cls)
	for _, c := range cls {
		rs := byClass[c]
		fmt.Printf("## %s\n\n", c)

		fmt.Println("### Ingest\n\n| | sustained lines/s | MB/s | push p50 / p99 ms | CPU cores | memory MB, max (anonymous) | first step that fell behind |\n|---|---|---|---|---|---|---|")
		for _, r := range rs {
			var ok, bad *IngestStep
			for i := range r.Ingest {
				if r.Ingest[i].OK {
					ok = &r.Ingest[i]
				} else if bad == nil {
					bad = &r.Ingest[i]
				}
			}
			row := fmt.Sprintf("| %s | ", r.Target)
			if ok != nil {
				row += fmt.Sprintf("%s | %.1f | %.0f / %.0f | %.2f | %.0f (%.0f) | ", num(ok.Achieved), ok.MBps, ok.P50, ok.P99, ok.Cores, ok.MemMaxMB, ok.AnonMaxMB)
			} else {
				row += "- | - | - | - | - | "
			}
			if bad != nil {
				row += fmt.Sprintf("asked %s, got %s, p99 %.0f ms, %d errors, drain %.0f s |", num(bad.Target), num(bad.Achieved), bad.P99, bad.Errors, bad.Drain)
			} else {
				row += "- |"
			}
			fmt.Println(row)
		}
		fmt.Println("\nEvery step:\n\n| | asked lines/s | got lines/s | MB/s | p50 / p99 ms | errors | CPU cores | memory MB max (anonymous) | drain s |\n|---|---|---|---|---|---|---|---|---|")
		for _, r := range rs {
			for _, s := range r.Ingest {
				fmt.Printf("| %s | %s | %s | %.1f | %.0f / %.0f | %d | %.2f | %.0f (%.0f) | %.0f |\n", r.Target, num(s.Target), num(s.Achieved), s.MBps, s.P50, s.P99, s.Errors, s.Cores, s.MemMaxMB, s.AnonMaxMB, s.Drain)
			}
		}

		fmt.Println("\n### Storage\n\n| | raw GB pushed | lines | burst push, an hour's lines at a time (lines/s, MB/s) | memory MB max | flush and stop s | on disk MB | raw ÷ disk | on disk by part (MB) |\n|---|---|---|---|---|---|---|---|---|")
		for _, r := range rs {
			if r.Fill == nil {
				continue
			}
			var parts []string
			for k, v := range r.Disk {
				if k != "total" && v > 1e6 {
					parts = append(parts, fmt.Sprintf("%s %.0f", k, float64(v)/1e6))
				}
			}
			slices.Sort(parts)
			fmt.Printf("| %s | %.2f | %s | %s, %.1f | %.0f | %.0f | %.0f | %.1f | %s |\n", r.Target, float64(r.Fill.Bytes)/1e9, num(float64(r.Fill.Lines)),
				num(r.Fill.LinesPerSec), r.Fill.MBps, r.FillUsage.MemMaxMB, r.Flush, float64(r.Disk["total"])/1e6,
				float64(r.Fill.Bytes)/float64(max(1, r.Disk["total"])), strings.Join(parts, ", "))
		}

		fmt.Print("\n### Queries\n\nms, cold (first run after a restart) / warm (median of the later runs). For queries that read over 100 MB, " +
			"MB/s is the lines in the query's range (the smallest count the servers give: Loki counts lines it reads twice " +
			"where a chunk spans two parts) divided by the cold time.\n\n| query |")
		for _, r := range rs {
			fmt.Printf(" %s |", r.Target)
		}
		fmt.Print(" results |\n|---|")
		for range rs {
			fmt.Print("---|")
		}
		fmt.Println("---|")
		for _, q := range benchQueries() {
			var results []string
			inRange, asked := int64(math.MaxInt64), false
			for _, r := range rs {
				if x := r.query(q.Name); x != nil {
					asked = true
					if x.Cold.Error == "" && x.Cold.BytesProcessed > 0 {
						inRange = min(inRange, x.Cold.BytesProcessed)
					}
				}
			}
			if !asked { // the quick run asks only some
				continue
			}
			fmt.Printf("| `%s` |", q.Name)
			for _, r := range rs {
				x := r.query(q.Name)
				if x == nil {
					fmt.Print(" - |")
					continue
				}
				cell := fmt.Sprintf(" %s / %s", msCell(x.Cold), msCell(x.Warm))
				if inRange > 100e6 && inRange < math.MaxInt64 && x.Cold.Error == "" {
					cell += fmt.Sprintf(" (%.0f MB/s)", float64(inRange)/1e6/(x.Cold.Total/1000))
				}
				fmt.Print(cell + " |")
				results = append(results, fmt.Sprint(x.Cold.Results))
			}
			fmt.Printf(" %s |\n", strings.Join(results, " / "))
		}

		fmt.Println("\n### Live tails\n\n| | tails | delivered / expected (said dropped) | latency p50 / p99 / max ms | CPU cores |\n|---|---|---|---|---|")
		for _, r := range rs {
			for _, t := range r.Tail {
				fmt.Printf("| %s | %d | %s / %s (%s) | %.0f / %.0f / %.0f | %.2f |\n", r.Target, t.Clients, num(float64(t.Delivered)), num(float64(t.Expected)), num(float64(t.Dropped)), t.P50, t.P99, t.Max, t.Cores)
			}
		}

		fmt.Println("\n### Idle\n\nAnonymous memory is the process's own (≈ RSS less shared files); memory is as `docker stats` shows it, with the file cache it uses.\n\n| | empty: CPU cores, anonymous MB, memory MB | with the data: CPU cores, anonymous MB, memory MB |\n|---|---|---|")
		for _, r := range rs {
			fmt.Printf("| %s | %s | %s |\n", r.Target, idleCell(r.IdleEmpty), idleCell(r.IdleLoaded))
		}
		for _, r := range rs {
			for _, n := range r.Notes {
				fmt.Printf("\n- %s: %s\n", r.Target, n)
			}
		}
		fmt.Println()
	}
	compare(res, keys)
}

// compare prints each result that has a later run of the same target and class (run with -label), side by side.
func compare(res Results, keys []string) {
	for _, k := range keys {
		r := res[k]
		base := r.Target + "/" + r.Class
		if k == base {
			continue
		}
		b := res[base]
		if b == nil {
			continue
		}
		fmt.Printf("## %s: %s against before\n\n| | before | %s |\n|---|---|---|\n", base, strings.TrimPrefix(k, base), strings.TrimPrefix(k, base))
		fmt.Printf("| sustained ingest, lines/s | %s | %s |\n", num(b.MaxRate), num(r.MaxRate))
		best := func(r *Result) string { // the most it took, at any step
			var x *IngestStep
			for i := range r.Ingest {
				if x == nil || r.Ingest[i].Achieved > x.Achieved {
					x = &r.Ingest[i]
				}
			}
			if x == nil {
				return "-"
			}
			return fmt.Sprintf("%s (%.2f cores)", num(x.Achieved), x.Cores)
		}
		fmt.Printf("| most taken in a step, lines/s | %s | %s |\n", best(b), best(r))
		if b.Fill != nil && r.Fill != nil {
			fmt.Printf("| burst push, lines/s | %s | %s |\n", num(b.Fill.LinesPerSec), num(r.Fill.LinesPerSec))
			fmt.Printf("| on disk MB | %.0f | %.0f |\n", float64(b.Disk["total"])/1e6, float64(r.Disk["total"])/1e6)
		}
		for _, q := range benchQueries() {
			if x, y := b.query(q.Name), r.query(q.Name); x != nil && y != nil {
				fmt.Printf("| `%s`, cold / warm ms | %s / %s | %s / %s |\n", q.Name, msCell(x.Cold), msCell(x.Warm), msCell(y.Cold), msCell(y.Warm))
			}
		}
		fmt.Println()
	}
}

func msCell(q queryRun) string {
	var n int
	switch {
	case q.Error == "" && q.Status == 200:
		return num(q.Total)
	case strings.Contains(q.Error, "EOF") || strings.Contains(q.Error, "connection re") || strings.Contains(q.Error, "no such host") || strings.Contains(q.Error, "dial tcp"):
		return "server killed"
	case strings.Contains(q.Error, "deadline exceeded") || strings.Contains(q.Error, "timeout"):
		return fmt.Sprintf("timed out (%s)", num(q.Total))
	}
	if _, err := fmt.Sscanf(q.Error[strings.Index(q.Error, "gives ")+6:], "%d", &n); err == nil && strings.Contains(q.Error, "series, over") {
		return fmt.Sprintf("refused: %d series", n)
	}
	return fmt.Sprintf("error (%.40s)", strings.ReplaceAll(q.Error, "|", "\\|"))
}

func idleCell(id *Idle) string {
	if id == nil {
		return "-"
	}
	return fmt.Sprintf("%.3f, %.0f, %.0f", id.Cores, id.AnonAvgMB, id.MemAvgMB)
}

// num prints a number with thousands separated: 12,345.
func num(x float64) string {
	s := fmt.Sprintf("%.0f", x)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// query is the result's run of the named query, if it asked it.
func (r *Result) query(name string) *QueryResult {
	for i := range r.Queries {
		if r.Queries[i].Name == name {
			return &r.Queries[i]
		}
	}
	return nil
}
