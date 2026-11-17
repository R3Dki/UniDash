package unidash

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// TestSourceState: each server source gets a private folder of its own for what it keeps, and only for safe names.
func TestSourceState(t *testing.T) {
	s := testServer(t, func(*State) {})
	env := s.sourceEnv("scheduler")
	i := slices.IndexFunc(env, func(v string) bool { return strings.HasPrefix(v, "UNIDASH_STATE=") })
	if i < 0 {
		t.Fatalf("no UNIDASH_STATE in %v", env)
	}
	fi, err := os.Stat(strings.TrimPrefix(env[i], "UNIDASH_STATE="))
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("state folder: %v %v", fi, err)
	}
	if slices.ContainsFunc(s.sourceEnv("../x"), func(v string) bool { return strings.HasPrefix(v, "UNIDASH_STATE=") }) {
		t.Fatal("a bad name got a state folder")
	}
}

// TestSourceOutbound: an organization's sources run with UNIDASH_OUTBOUND=restricted unless a server admin allowed
// internal addresses; its own admin can't allow them, and saving it again takes a server admin's allowance back.
func TestSourceOutbound(t *testing.T) {
	t.Parallel()
	s, do := orgsRig(t)
	restricted := func(name string) bool { return slices.Contains(s.sourceEnv(name), "UNIDASH_OUTBOUND=restricted") }
	if restricted("src1") || !restricted("src2") {
		t.Fatalf("main's source restricted %v, organization 2's %v", restricted("src1"), restricted("src2"))
	}
	body := `{"module":"logs","settings":{},"internal":true}`
	if code, b := do("PUT", "/api/instances/src2", "bob", body); code != 204 {
		t.Fatalf("bob saves his source: %d %s", code, b)
	}
	if !restricted("src2") {
		t.Error("an organization's admin allowed internal addresses")
	}
	if code, b := do("PUT", "/api/instances/src2", "admin", body, "Cookie", "2"); code != 204 || restricted("src2") {
		t.Errorf("a server admin allows them: %d %s, restricted %v", code, b, restricted("src2"))
	}
	if _, b := do("GET", "/api/instances", "bob", ""); !strings.Contains(b, `"internal":true`) {
		t.Errorf("the list doesn't say so: %s", b)
	}
	do("PUT", "/api/instances/src2", "bob", body)
	if !restricted("src2") {
		t.Error("bob saving it again kept the allowance")
	}
}
