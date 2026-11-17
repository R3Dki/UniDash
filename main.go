// Command unidash (UniDash) is a modular home dashboard. "serve" runs the web server, which shows data
// from module scripts; "agent" runs modules on another machine and streams their output to it. The code
// is in src; this only hands it the docs, which the assistant searches, and starts it.
package main

import (
	"embed"

	unidash "unidash/src"
)

//go:embed docs/*.md README.md
var docs embed.FS

func main() {
	unidash.Docs = docs
	unidash.Main()
}
