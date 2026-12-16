package unidash

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestAPIDocsMatchOpenAPI keeps docs/api.md's endpoint tables and web/openapi.json in step (and so, with
// TestOpenAPICoversRoutes, the code): every "| `METHOD /path` |" row must be an operation in openapi.json, and every
// operation there must have a row, but those marked x-internal (agents', cluster instances' and devices' own), which
// api.md leaves to openapi.json.
func TestAPIDocsMatchOpenAPI(t *testing.T) {
	b, err := os.ReadFile("web/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Internal bool `json:"x-internal"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	md, err := os.ReadFile("../docs/api.md")
	if err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile("^\\| `([A-Z]+) (/[^`?\\s]*)[^`]*` \\|")
	documented := map[string]bool{}
	for i, line := range strings.Split(string(md), "\n") {
		if m := row.FindStringSubmatch(line); m != nil {
			p := m[1] + " " + m[2]
			documented[p] = true
			if _, ok := doc.Paths[m[2]][strings.ToLower(m[1])]; !ok {
				t.Errorf("docs/api.md:%d documents %s, which openapi.json doesn't describe", i+1, p)
			}
		} else if strings.HasPrefix(line, "| `") && strings.Contains(line, " /") {
			t.Errorf("docs/api.md:%d: a table row this test can't read; write it as | `METHOD /path` | what | who |", i+1)
		}
	}
	if len(documented) < 200 {
		t.Fatalf("found only %d endpoints in docs/api.md: did its tables' format change?", len(documented))
	}
	for path, ops := range doc.Paths {
		for m, op := range ops {
			if p := strings.ToUpper(m) + " " + path; !op.Internal && !documented[p] {
				t.Errorf("openapi.json describes %s, which docs/api.md's endpoint tables don't list", p)
			}
		}
	}
}
