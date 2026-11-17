// Command bench measures UniDash's log pipeline against Grafana Loki on one machine: both in containers with the
// same CPU and memory limits, the same generated logs pushed by the same client with Loki's push API, and the same
// LogQL queries through Loki's query API. Method and results: docs/benchmarks.md.
//
//	go run ./scripts/bench run [-targets unidash-safe,unidash-fast,loki] [-classes server,pi] [-phases ingest,fill,query,tail,idle]
//	go run ./scripts/bench report        # the tables, from the results
//
// It needs Docker with alpine:3.22 and grafana/loki:latest; `client` is the load, run inside a container by `run`.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: bench run|report|client [flags]")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "run":
		runCmd(os.Args[2:])
	case "report":
		reportCmd(os.Args[2:])
	case "client":
		clientCmd(os.Args[2:])
	default:
		fmt.Fprintln(os.Stderr, "usage: bench run|report|client [flags]")
		os.Exit(2)
	}
}
