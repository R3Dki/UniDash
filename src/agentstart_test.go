package unidash

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// TestAgentStartsModules: an agent starts its modules once the server has its hello, by the server's config, so a
// module reading its records at start finds them; and by the saved config when the server can't be reached.
func TestAgentStartsModules(t *testing.T) {
	state, mods := t.TempDir(), t.TempDir()
	t.Setenv("STATE_DIRECTORY", state)
	os.MkdirAll(filepath.Join(mods, "probe"), 0o755)
	os.WriteFile(filepath.Join(mods, "probe", "module.json"), []byte(probeJSON), 0o644)
	os.WriteFile(filepath.Join(mods, "probe", "run"), []byte(probeRun), 0o755)
	running := func(a *agent) map[string]string {
		a.runsMu.Lock()
		defer a.runsMu.Unlock()
		if r := a.runs["probe"]; r != nil {
			return r.settings
		}
		return nil
	}

	hello, answer := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if r.URL.Path != "/api/agent/connect" {
			return
		}
		hello <- struct{}{}
		<-answer
		io.WriteString(w, `{"config":{"probe":{"settings":{"mode":"slow"}}}}`+"\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	a := newAgent(ctx, srv.URL, "x", loadModules(mods))
	done := make(chan struct{})
	go func() { a.run(); close(done) }()
	<-hello
	if s := running(a); s != nil {
		t.Errorf("a module started before the server had the agent's hello: %v", s)
	}
	close(answer)
	waitFor(t, func() bool { return running(a)["mode"] == "slow" })
	cancel()
	<-done

	os.WriteFile(filepath.Join(state, "config.json"), []byte(`{"probe":{"settings":{"mode":"fast"}}}`), 0o600)
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	a, done = newAgent(ctx, "http://127.0.0.1:1", "x", loadModules(mods)), make(chan struct{})
	go func() { a.run(); close(done) }()
	waitFor(t, func() bool { return running(a)["mode"] == "fast" })
	cancel()
	<-done
}
