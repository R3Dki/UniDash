package unidash

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestOpenAPICoversRoutes keeps web/openapi.json and the server's /api routes in step: every route registered in
// the source (found by reading it) must be described, and every described one must be registered.
func TestOpenAPICoversRoutes(t *testing.T) {
	s := testServer(t, func(*State) {})
	s.cluster = &cluster{} // the cluster's routes too
	s.handler()
	b, err := os.ReadFile("web/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Permission string         `json:"x-permission"`
			Responses  map[string]any `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	wild := regexp.MustCompile(`\{[^}]+\}`)
	registered := func(pattern string) bool { // pattern is "METHOD /path"; the mux must answer for it with that very pattern
		if pattern == "GET /api/provisioning" { // provGuard's own mux answers it, in front of s.mux (provision_server.go)
			return true
		}
		method, path, _ := strings.Cut(pattern, " ")
		_, got := s.mux.Handler(httptest.NewRequest(method, wild.ReplaceAllString(path, "w1"), nil))
		return got == pattern
	}
	described := map[string]bool{}
	for path, ops := range doc.Paths {
		for m, op := range ops {
			p := strings.ToUpper(m) + " " + path
			described[p] = true
			if !registered(p) {
				t.Errorf("openapi.json describes %s, which isn't a route", p)
			}
			if op.Permission == "" || len(op.Responses) == 0 {
				t.Errorf("openapi.json: %s needs x-permission and responses", p)
			}
		}
	}
	found := sourceRoutes(t)
	if len(found) < 200 {
		t.Fatalf("found only %d routes in the source: is sourceRoutes broken?", len(found))
	}
	for _, p := range found {
		if registered(p) && !described[p] {
			t.Errorf("route %s is missing from web/openapi.json (and docs/api.md)", p)
		}
	}
}

// sourceRoutes reads the package's mux.HandleFunc and mux.Handle calls and returns their /api patterns, expanding a
// pattern built in a loop over a literal list or map ("GET "+p+"/query" for p in […]).
func sourceRoutes(t *testing.T) []string {
	fset := token.NewFileSet()
	files, _ := filepath.Glob("*.go")
	var out []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		var stack []ast.Node
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, n)
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "HandleFunc" && sel.Sel.Name != "Handle" {
				return true
			}
			pats, ok := evalPattern(call.Args[0], stack)
			if !ok {
				if strings.Contains(prefixOf(call.Args[0]), " /api/") {
					t.Errorf("%s: can't read the route's pattern; build it from literals", fset.Position(call.Pos()))
				}
				return true
			}
			for _, p := range pats {
				if _, path, _ := strings.Cut(p, " "); strings.HasPrefix(path, "/api/") {
					out = append(out, p)
				}
			}
			return true
		})
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// evalPattern gives the strings e can be: a literal, a sum of them, or a loop's variable over a literal list or map.
func evalPattern(e ast.Expr, stack []ast.Node) ([]string, bool) {
	switch e := e.(type) {
	case *ast.BasicLit:
		s, err := strconv.Unquote(e.Value)
		return []string{s}, err == nil
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return nil, false
		}
		xs, ok1 := evalPattern(e.X, stack)
		ys, ok2 := evalPattern(e.Y, stack)
		var out []string
		for _, x := range xs {
			for _, y := range ys {
				out = append(out, x+y)
			}
		}
		return out, ok1 && ok2
	case *ast.Ident:
		for i := len(stack) - 1; i >= 0; i-- {
			rs, ok := stack[i].(*ast.RangeStmt)
			if !ok {
				continue
			}
			lit, ok := rs.X.(*ast.CompositeLit)
			key, _ := rs.Key.(*ast.Ident)
			val, _ := rs.Value.(*ast.Ident)
			if !ok || (key == nil || key.Name != e.Name) && (val == nil || val.Name != e.Name) {
				continue
			}
			_, isMap := lit.Type.(*ast.MapType)
			var out []string
			for _, el := range lit.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					el = kv.Value
					if key != nil && key.Name == e.Name {
						el = kv.Key
					}
				} else if isMap || key != nil && key.Name == e.Name {
					return nil, false // a slice's index
				}
				vs, ok := evalPattern(el, stack)
				if !ok {
					return nil, false
				}
				out = append(out, vs...)
			}
			return out, true
		}
	}
	return nil, false
}

// prefixOf is the literal start of a pattern expression, enough to tell whether it's an /api route.
func prefixOf(e ast.Expr) string {
	for {
		switch x := e.(type) {
		case *ast.BinaryExpr:
			e = x.X
		case *ast.BasicLit:
			s, _ := strconv.Unquote(x.Value)
			return s
		default:
			return ""
		}
	}
}

func TestOpenAPIServed(t *testing.T) {
	s := testServer(t, func(*State) {})
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, httptest.NewRequest("GET", "/api/openapi.json", nil)) // no login
	var doc map[string]any
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &doc) != nil || doc["openapi"] == nil {
		t.Fatalf("GET /api/openapi.json: %d %.100s", w.Code, w.Body)
	}
}

// TestTokenRemoteControl: what this round added or changed for API tokens.
func TestTokenRemoteControl(t *testing.T) {
	s, do := orgsRig(t)
	soon := time.Now().Add(time.Hour).Unix()
	s.st.update(func(st *State) error {
		st.Tokens[hashToken("udt_root")] = &APIToken{ID: "t8", Name: "ci", User: "admin", Scope: "full", Expires: soon}
		st.Tokens[hashToken("udt_rootread")] = &APIToken{ID: "t9", Name: "ro", User: "admin", Scope: "read"}
		return nil
	})

	if code, b := do("GET", "/api/info", "udt_rootread", ""); code != 200 || !strings.Contains(b, `"version"`) || !strings.Contains(b, `"orgsOn":true`) {
		t.Errorf("GET /api/info: %d %s", code, b)
	}
	if code, _ := do("GET", "/api/info", "", ""); code != 401 {
		t.Errorf("GET /api/info without login: %d", code)
	}
	if _, b := do("GET", "/api/me", "udt_root", ""); !strings.Contains(b, `"token":{"expires":`+strconv.FormatInt(soon, 10)+`,"id":"t8","name":"ci","scope":"full"}`) {
		t.Errorf("GET /api/me with a token: %s", b)
	}
	if _, b := do("GET", "/api/me", "admin", ""); strings.Contains(b, `"token"`) {
		t.Errorf("GET /api/me with a session names a token: %s", b)
	}

	// Loki's POST series only reads, so a read token may send it; other POSTs stay full-scope only.
	if code, b := do("POST", "/api/v1/series", "udt_rootread", "match[]={job=\"x\"}", "Content-Type", "application/x-www-form-urlencoded"); code != 200 {
		t.Errorf("read token, POST /api/v1/series: %d %s", code, b)
	}
	if code, _ := do("POST", "/api/backups", "udt_rootread", ""); code != 401 {
		t.Errorf("read token, POST /api/backups: %d", code)
	}

	// Backups: made and deleted with a token, audited as that token.
	code, b := do("POST", "/api/backups", "udt_root", "")
	var bk struct{ Name string }
	if json.Unmarshal([]byte(b), &bk); code != 200 || bk.Name == "" {
		t.Fatalf("POST /api/backups: %d %s", code, b)
	}
	if code, _ := do("DELETE", "/api/backups/"+bk.Name, "udt_alice", ""); code != 403 {
		t.Errorf("DELETE a backup as a user: %d", code)
	}
	if code, _ := do("DELETE", "/api/backups/"+bk.Name, "udt_root", ""); code != 204 {
		t.Errorf("DELETE /api/backups/%s: %d", bk.Name, code)
	}
	if code, _ := do("DELETE", "/api/backups/"+bk.Name, "udt_root", ""); code != 404 {
		t.Errorf("DELETE a deleted backup: %d", code)
	}
	if code, _ := do("DELETE", "/api/backups/..", "udt_root", ""); code != 404 {
		t.Errorf("DELETE /api/backups/..: %d", code)
	}
	if !slices.ContainsFunc(s.auditEntries(20, "1"), func(e auditEntry) bool {
		return e.What == "Deleted backup "+bk.Name && e.User == "admin" && e.Via == "token ci (t8)"
	}) {
		t.Errorf("no audit entry for the deletion via the token: %+v", s.auditEntries(5, "1"))
	}

	// Kept to logins: one's own password, and switching organization.
	if code, b := do("POST", "/api/password", "udt_root", `{"old":"x","new":"12345678"}`); code != 403 {
		t.Errorf("POST /api/password with a token: %d %s", code, b)
	}
	if code, _ := do("POST", "/api/me/org", "udt_carol2", `{"org":1}`); code != 400 {
		t.Errorf("POST /api/me/org with a token: %d", code)
	}

	// A token makes tokens no longer-lived than itself.
	code, b = do("POST", "/api/tokens", "udt_root", `{"name":"child","user":"alice","scope":"full","days":0}`)
	if code != 200 {
		t.Fatalf("POST /api/tokens with a token: %d %s", code, b)
	}
	var made struct{ Token string }
	json.Unmarshal([]byte(b), &made)
	s.st.view(func(st *State) {
		if c := st.Tokens[hashToken(made.Token)]; c == nil || c.Expires != soon {
			t.Errorf("a token's token: %+v, want it to expire at %d", c, soon)
		}
	})
	if _, b := do("GET", "/api/tokens", "udt_bob", ""); !strings.Contains(b, `"tokens":[`) {
		t.Errorf("GET /api/tokens: %s", b)
	}
}
