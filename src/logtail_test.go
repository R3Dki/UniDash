package unidash

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// startTail runs a tailer with short timings, writing its state in dir, until the test stops it.
func startTail(t *testing.T, dir string, fromStart bool, multi string, globs ...string) (*syncBuf, func()) {
	t.Helper()
	tl := &fileTailer{globs: globs, state: dir, fromStart: fromStart, poll: 10 * time.Millisecond, rescan: 50 * time.Millisecond, wait: 200 * time.Millisecond}
	if multi != "" {
		tl.multi = regexp.MustCompile(multi)
	}
	out := &syncBuf{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- tl.run(ctx, out) }()
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(stop)
	return out, stop
}

func tailEntries(t *testing.T, out *syncBuf) []sourceEntry {
	t.Helper()
	var es []sourceEntry
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if l == "" {
			continue
		}
		var e sourceEntry
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatalf("bad entry %q: %v", l, err)
		}
		es = append(es, e)
	}
	return es
}

// waitEntries waits until out has n entries and returns their lines.
func waitEntries(t *testing.T, out *syncBuf, n int) []string {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		es := tailEntries(t, out)
		if len(es) >= n || time.Now().After(deadline) {
			var lines []string
			for _, e := range es {
				lines = append(lines, e.Line)
			}
			if len(es) != n {
				t.Fatalf("want %d entries, got %q", n, lines)
			}
			return lines
		}
	}
}

func waitFile(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
	}
	t.Fatalf("%s never appeared", path)
}

func appendFile(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(s)
	f.Close()
}

func TestTailAppend(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "a.log")
	appendFile(t, log, "old\n")
	out, _ := startTail(t, dir, false, "", log)
	waitFile(t, filepath.Join(dir, "positions.json")) // it has started, at the end of a.log
	appendFile(t, log, "one\r\ntwo\npar")
	if got := waitEntries(t, out, 2); got[0] != "one" || got[1] != "two" {
		t.Fatalf("got %q", got)
	}
	time.Sleep(50 * time.Millisecond)
	waitEntries(t, out, 2) // a line without its newline waits for it
	appendFile(t, log, "tial\n")
	if got := waitEntries(t, out, 3); got[2] != "partial" {
		t.Fatalf("got %q", got)
	}
	e := tailEntries(t, out)[0]
	if _, err := time.Parse(time.RFC3339Nano, e.TS); err != nil || e.Labels["file"] != log || len(e.Labels) != 1 {
		t.Fatalf("bad entry %+v", e)
	}
}

func TestTailGlobstar(t *testing.T) {
	dir := t.TempDir()
	out, _ := startTail(t, dir, true, "", filepath.Join(dir, "logs", "**", "*.log"))
	os.MkdirAll(filepath.Join(dir, "logs", "x", "y"), 0o755)
	appendFile(t, filepath.Join(dir, "logs", "top.log"), "top\n")
	appendFile(t, filepath.Join(dir, "logs", "x", "y", "deep.log"), "deep\n")
	appendFile(t, filepath.Join(dir, "logs", "x", "skip.txt"), "skip\n")
	appendFile(t, filepath.Join(dir, "other.log"), "other\n")
	waitEntries(t, out, 2)
	time.Sleep(100 * time.Millisecond)
	files := map[string]string{}
	for _, e := range tailEntries(t, out) {
		files[e.Line] = e.Labels["file"]
	}
	if len(files) != 2 || files["top"] != filepath.Join(dir, "logs", "top.log") || files["deep"] != filepath.Join(dir, "logs", "x", "y", "deep.log") {
		t.Fatalf("got %v", files)
	}
}

func TestTailRotateRename(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := filepath.Join(dir, "a.log")
	w, err := os.Create(log)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	w.WriteString("1\n")
	out, _ := startTail(t, dir, true, "", log)
	waitEntries(t, out, 1)
	os.Rename(log, log+".1")
	w.WriteString("2\n") // the program writes to the old file a little longer
	appendFile(t, log, "3\n")
	got := waitEntries(t, out, 3)
	time.Sleep(300 * time.Millisecond)
	if got = waitEntries(t, out, 3); got[0] != "1" || got[1]+got[2] != "23" && got[1]+got[2] != "32" {
		t.Fatalf("got %q", got)
	}
	for _, e := range tailEntries(t, out) {
		if e.Labels["file"] != log {
			t.Fatalf("bad label in %+v", e)
		}
	}
}

func TestTailCopyTruncate(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "a.log")
	appendFile(t, log, "1\n2\n")
	out, _ := startTail(t, dir, true, "", log)
	waitEntries(t, out, 2)
	os.Truncate(log, 0)
	appendFile(t, log, "3\n")
	if got := waitEntries(t, out, 3); got[2] != "3" {
		t.Fatalf("got %q", got)
	}
}

func TestTailResume(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.log"), filepath.Join(dir, "b.log")
	appendFile(t, a, "a\nb\n")
	out, stop := startTail(t, dir, true, "", filepath.Join(dir, "*.log"))
	waitEntries(t, out, 2)
	stop()
	appendFile(t, a, "c\n")
	appendFile(t, b, "new while stopped\n") // never seen, and -from end: skipped
	out, _ = startTail(t, dir, false, "", filepath.Join(dir, "*.log"))
	waitEntries(t, out, 1)
	time.Sleep(100 * time.Millisecond)
	if got := waitEntries(t, out, 1); got[0] != "c" {
		t.Fatalf("got %q", got)
	}
	appendFile(t, b, "later\n")
	if got := waitEntries(t, out, 2); got[1] != "later" {
		t.Fatalf("got %q", got)
	}
}

func TestTailMultiline(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "app.log")
	appendFile(t, log, "")
	out, stop := startTail(t, dir, true, `^\d{4}-\d\d-\d\d `, log)
	waitFile(t, filepath.Join(dir, "positions.json"))
	trace := "2026-11-14 10:00:00 ERROR request failed\n" +
		"java.lang.IllegalStateException: boom\n" +
		"\tat com.example.Shop.buy(Shop.java:42)\n" +
		"\tat com.example.Main.main(Main.java:7)\n" +
		"Caused by: java.io.IOException: disk full\n" +
		"\t... 2 more\n"
	start := time.Now()
	appendFile(t, log, "continued from before\n"+trace+"2026-11-14 10:00:01 INFO next\n")
	got := waitEntries(t, out, 3)
	if got[0] != "continued from before" || got[1] != strings.TrimSuffix(trace, "\n") || got[2] != "2026-11-14 10:00:01 INFO next" {
		t.Fatalf("got %q", got)
	}
	if time.Since(start) < 200*time.Millisecond {
		t.Error("the last entry was sent before it had been idle for the wait")
	}
	stop()
	b, _ := os.ReadFile(filepath.Join(dir, "positions.json"))
	st, _ := os.Stat(log)
	var pos map[string]tailPos
	if json.Unmarshal(b, &pos); pos[fileID(st)].Offset != st.Size() || pos[fileID(st)].Path != log {
		t.Fatalf("positions %s, size %d", b, st.Size())
	}
}

func TestTailGlobMatch(t *testing.T) {
	for _, c := range []struct {
		pat, path string
		want      bool
	}{
		{"/var/log/**/*.log", "/var/log/a.log", true},
		{"/var/log/**/*.log", "/var/log/x/y/a.log", true},
		{"/var/log/**/*.log", "/var/log/x/a.txt", false},
		{"/srv/*/logs/**", "/srv/app/logs/a/b", true},
		{"/srv/*/logs/**", "/srv/app/data/a", false},
	} {
		if got := globMatch(strings.Split(c.pat, "/"), strings.Split(c.path, "/"), false); got != c.want {
			t.Errorf("%s ~ %s: got %v", c.pat, c.path, got)
		}
	}
	if !globMatch(strings.Split("/srv/*/logs/**", "/"), strings.Split("/srv/app", "/"), true) ||
		globMatch(strings.Split("/srv/*/logs/**", "/"), strings.Split("/srv/app/data", "/"), true) {
		t.Error("folders on the way to a match are wrong")
	}
}

// TestTailShippedModules reads an entry, as tail and docker-logs print them, with the files and
// docker modules as shipped.
func TestTailShippedModules(t *testing.T) {
	mods := loadModules(modulesRepo(t))
	at := time.Now().Add(-time.Hour)
	ts := at.UTC().Format(time.RFC3339Nano)
	for id, c := range map[string]struct{ entry, label, value string }{
		"files":  {`{"ts":"` + ts + `","line":"ERROR boom","labels":{"file":"/var/log/app.log"}}`, "file", "/var/log/app.log"},
		"docker": {`{"ts":"` + ts + `","line":"ERROR boom","labels":{"container":"web","image":"nginx","stream":"stderr"}}`, "container", "web"},
	} {
		m := mods[id]
		if m == nil || m.Logs == nil || !m.Widget && len(m.Layout) == 0 && !slices.ContainsFunc(m.Widgets, func(k WidgetKind) bool { return len(k.Layout) > 0 }) {
			t.Errorf("the %s module didn't load as a log module with a widget", id)
			continue
		}
		l := m.Logs.parse([]byte(c.entry), time.Now().UnixNano(), 1000)
		if len(l) != 1 || l[0].line != "ERROR boom" || l[0].ts != at.UnixNano() ||
			l[0].labels[c.label] != c.value || l[0].labels["level"] != "error" {
			t.Errorf("%s: %+v", id, l)
		}
	}
}
