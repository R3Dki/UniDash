//go:build linux

package test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestDockerLogsReal runs `unidash docker-logs` on the real Docker or Podman socket ($DOCKER_HOST, else the docker
// command's), with the local alpine:3.22 image. Its containers are named unidash-test-*.
func TestDockerLogsReal(t *testing.T) {
	if os.Getenv("UNIDASH_TEST_DOCKER") != "1" {
		t.Skip("set UNIDASH_TEST_DOCKER=1 to test against the real Docker socket")
	}
	sock := os.Getenv("DOCKER_HOST")
	if sock == "" {
		out, err := exec.Command("docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").Output()
		if err != nil {
			t.Fatalf("docker context inspect: %v", err)
		}
		sock = strings.TrimSpace(string(out))
	}
	sock, ok := strings.CutPrefix(sock, "unix://")
	if !ok {
		t.Skipf("not a unix socket: %s", sock)
	}
	t.Logf("socket %s", sock)
	bin := unidashBin(t)
	cli := func(args ...string) *exec.Cmd {
		return exec.Command("docker", append([]string{"-H", "unix://" + sock}, args...)...)
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := cli(args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	removeAll := func() {
		ids, _ := cli("ps", "-aq", "--filter", "name=unidash-test-").Output()
		if f := strings.Fields(string(ids)); len(f) > 0 {
			cli(append([]string{"rm", "-f"}, f...)...).Run()
		}
	}
	removeAll()
	t.Cleanup(removeAll)
	if err := cli("image", "inspect", "alpine:3.22").Run(); err != nil {
		t.Skip("no local alpine:3.22 image")
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}

	state := t.TempDir()
	// follow runs `unidash docker-logs` with its state in state; stop stops it as systemd would, with SIGTERM.
	follow := func() (*e2eLog, func()) {
		out, logs := &e2eLog{}, &e2eLog{}
		cmd := exec.Command(bin, "docker-logs", "-socket", sock, "-state", state)
		cmd.Stdout, cmd.Stderr = out, logs
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { cmd.Wait(); close(done) }()
		var once sync.Once
		stop := func() {
			once.Do(func() {
				cmd.Process.Signal(syscall.SIGTERM)
				select {
				case <-done:
				case <-time.After(15 * time.Second):
					t.Errorf("docker-logs didn't stop on SIGTERM:\n%s", logs.String())
					cmd.Process.Kill()
					<-done
				}
			})
		}
		t.Cleanup(func() {
			stop()
			if t.Failed() {
				t.Logf("docker-logs' log:\n%s", logs.String())
			}
		})
		return out, stop
	}
	// saved is what docker-logs keeps in containers.json: each container's time of its last line sent.
	saved := func() map[string]time.Time {
		var last map[string]time.Time
		b, _ := os.ReadFile(filepath.Join(state, "containers.json"))
		json.Unmarshal(b, &last)
		return last
	}
	// of lists a container's entries in out, as "stream time line".
	of := func(out *e2eLog, name string) []string {
		var got []string
		for _, e := range tailEntries(t, out) {
			if e.Labels["container"] == name {
				if e.Labels["image"] != "alpine:3.22" || len(e.Labels) != 3 {
					t.Errorf("%s: labels %v", name, e.Labels)
				}
				got = append(got, e.Labels["stream"]+" "+e.TS+" "+e.Line)
			}
		}
		return got
	}
	text := func(entries []string) []string {
		var lines []string
		for _, e := range entries {
			stream, rest, _ := strings.Cut(e, " ")
			_, line, _ := strings.Cut(rest, " ")
			lines = append(lines, stream+" "+line)
		}
		return lines
	}
	// logs is what docker logs has for a container, in the same form.
	logs := func(name string) []string {
		t.Helper()
		var so, se bytes.Buffer
		cmd := cli("logs", "-t", name)
		cmd.Stdout, cmd.Stderr = &so, &se
		if err := cmd.Run(); err != nil {
			t.Fatalf("docker logs %s: %v\n%s", name, err, se.String())
		}
		var got []string
		for stream, b := range map[string]string{"stdout": so.String(), "stderr": se.String()} {
			for _, l := range strings.Split(strings.TrimSuffix(b, "\n"), "\n") {
				ts, line, _ := strings.Cut(l, " ")
				if at, err := time.Parse(time.RFC3339Nano, ts); err == nil {
					got = append(got, stream+" "+at.Format(time.RFC3339Nano)+" "+line)
				}
			}
		}
		return got
	}
	id := func(name string) string { return docker("inspect", "-f", "{{.Id}}", name) }
	run := func(name string, args ...string) string {
		return docker(append([]string{"run", "-d", "--name", name}, args...)...)
	}
	// A ticker counts its runs in /r, so a restarted one says "tick 2.1".
	const ticker = `r=$(cat /r 2>/dev/null || echo 0); r=$((r+1)); echo $r > /r; i=0; while :; do i=$((i+1)); echo "tick $r.$i"; sleep 0.05; done`
	long := strings.Repeat("x", 100_000) // Docker splits lines over 16 KB

	out1, stop1 := follow()
	run("unidash-test-plain", "alpine:3.22", "sh", "-c", `echo out1; echo err1 >&2; printf 'multi\nline\n'; `+
		`echo '2026-01-02T03:04:05Z the app writes its own time'; printf 'ünïcode ✓\r\n'; head -c 100000 /dev/zero | tr '\0' x; echo; `+
		`echo err2 >&2; exec sleep 600`)
	run("unidash-test-tty", "-t", "alpine:3.22", "sh", "-c", `echo out1; echo err1 >&2; printf 'multi\nline\n'; head -c 100000 /dev/zero | tr '\0' x; echo; exec sleep 600`)
	run("unidash-test-ticker", "alpine:3.22", "sh", "-c", ticker)
	run("unidash-test-down", "alpine:3.22", "sh", "-c", ticker)
	run("unidash-test-gone", "alpine:3.22", "sh", "-c", ticker)
	run("unidash-test-short", "alpine:3.22", "sh", "-c", "echo quick; printf no-newline >&2")

	wantPlain := []string{"stdout out1", "stderr err1", "stdout multi", "stdout line", "stdout 2026-01-02T03:04:05Z the app writes its own time",
		"stdout ünïcode ✓", "stdout " + long, "stderr err2"}
	wait("the plain container", func() bool { return len(of(out1, "unidash-test-plain")) >= len(wantPlain) })
	if got := text(of(out1, "unidash-test-plain")); !slices.Equal(sorted(got), sorted(wantPlain)) {
		t.Errorf("plain container: got %.300q\nwant %.300q", got, wantPlain)
	}
	wantTTY := []string{"stdout out1", "stdout err1", "stdout multi", "stdout line", "stdout " + long}
	wait("the tty container", func() bool { return len(of(out1, "unidash-test-tty")) >= len(wantTTY) })
	if got := text(of(out1, "unidash-test-tty")); !slices.Equal(got, wantTTY) {
		t.Errorf("tty container: got %.300q\nwant %.300q", got, wantTTY)
	}
	for _, name := range []string{"unidash-test-ticker", "unidash-test-down", "unidash-test-gone"} {
		wait(name, func() bool { return len(of(out1, name)) >= 5 })
	}
	wait("the short container", func() bool { return len(of(out1, "unidash-test-short")) >= 2 })
	if got, want := of(out1, "unidash-test-short"), logs("unidash-test-short"); !slices.Equal(sorted(got), sorted(want)) {
		t.Errorf("short container: got %q, want %q", got, want)
	}

	// Removed while followed: it is forgotten, gone from containers.json, which had it.
	gone := id("unidash-test-gone")
	wait("the followed container saved", func() bool { _, ok := saved()[gone]; return ok })
	docker("rm", "-f", "unidash-test-gone")
	wait("the removed container to go", func() bool { _, ok := saved()[gone]; return !ok })

	// Stopped while UniDash is down: its last lines still come.
	stop1()
	time.Sleep(500 * time.Millisecond)
	docker("kill", "unidash-test-down")
	docker("wait", "unidash-test-down")
	out2, stop2 := follow()
	n1 := len(of(out1, "unidash-test-ticker"))
	wait("the ticker after the restart", func() bool { return len(of(out2, "unidash-test-ticker")) >= 5 })
	docker("kill", "unidash-test-ticker")
	docker("start", "unidash-test-ticker") // and it starts again
	wait("the ticker's second run", func() bool { return slices.Contains(text(of(out2, "unidash-test-ticker")), "stdout tick 2.5") })
	docker("kill", "unidash-test-ticker")
	for _, name := range []string{"unidash-test-ticker", "unidash-test-down"} {
		want := logs(name)
		got := func() []string { return append(of(out1, name), of(out2, name)...) }
		wait(name+"'s lines", func() bool { return len(got()) >= len(want) })
		if g := got(); !slices.Equal(g, want) {
			t.Errorf("%s: %d lines (%d before the restart), docker logs has %d\n%s", name, len(g), n1, len(want), diffT(g, want))
		}
	}
	// Once its logs end, its last line's time is saved.
	tick := id("unidash-test-ticker")
	all := of(out2, "unidash-test-ticker")
	_, rest, _ := strings.Cut(all[len(all)-1], " ")
	lastTS, _, _ := strings.Cut(rest, " ")
	wait("the ticker's last line saved", func() bool { return saved()[tick].Format(time.RFC3339Nano) == lastTS })
	for _, name := range []string{"unidash-test-plain", "unidash-test-tty", "unidash-test-short"} {
		if got := of(out2, name); len(got) > 0 {
			t.Errorf("%s again after the restart: %.200q", name, got)
		}
	}
	stop2()

	b, err := os.ReadFile(filepath.Join(state, "containers.json"))
	var last map[string]time.Time
	if err == nil {
		err = json.Unmarshal(b, &last)
	}
	if err != nil || len(last) != 5 {
		t.Errorf("containers.json: %v %s", err, b)
	}
}

// tailEntry is a log entry as `unidash tail` and `unidash docker-logs` print them.
type tailEntry struct {
	TS     string            `json:"ts"`
	Line   string            `json:"line"`
	Labels map[string]string `json:"labels"`
}

// tailEntries are the entries printed to out so far, but a last one not printed in full yet.
func tailEntries(t *testing.T, out *e2eLog) []tailEntry {
	t.Helper()
	text := out.String()
	var es []tailEntry
	for _, l := range strings.Split(text[:strings.LastIndexByte(text, '\n')+1], "\n") {
		if l == "" {
			continue
		}
		var e tailEntry
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatalf("bad entry %q: %v", l, err)
		}
		es = append(es, e)
	}
	return es
}

func sorted(s []string) []string { return slices.Sorted(slices.Values(s)) }

// diffT shows where two lists of lines part.
func diffT(got, want []string) string {
	i := 0
	for i < len(got) && i < len(want) && got[i] == want[i] {
		i++
	}
	return fmt.Sprintf("first difference at %d:\n got %q\nwant %q", i, got[i:min(len(got), i+3)], want[i:min(len(want), i+3)])
}
