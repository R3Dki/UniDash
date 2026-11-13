package main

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
