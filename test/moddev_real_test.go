//go:build linux

package test

// unidash module new and module dev as an author uses them: the built binary makes a module, runs it in a throwaway
// instance, logs in with the printed link, sees the module's dashboard and data, saves a change and sees it loaded,
// and stops it with Ctrl-C, which removes its data. It needs only the binary and /bin/sh.
// Run: UNIDASH_TEST_MODDEV=1 go test -p 1 -run TestModuleDevReal ./test/

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestModuleDevReal(t *testing.T) {
	if os.Getenv("UNIDASH_TEST_MODDEV") == "" {
		t.Skip("set UNIDASH_TEST_MODDEV=1 to run")
	}
	bin := unidashBin(t)
	dir := t.TempDir()
	if out, err := exec.Command(bin, "module", "new", "hello", "-dir", dir).CombinedOutput(); err != nil {
		t.Fatalf("module new: %v\n%s", err, out)
	}
	mod := filepath.Join(dir, "hello")
	for _, cmd := range [][]string{{"module", "check", mod}, {"module", "test", "-preview", filepath.Join(dir, "preview.png"), mod}} {
		if out, err := exec.Command(bin, cmd...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", strings.Join(cmd, " "), err, out)
		}
	}
	p := startProc(t, "module dev", bin, []string{"module", "dev", mod, "-settings", "every=1"}, nil)

	linkRe := regexp.MustCompile(`http://127\.0\.0\.1:\d+/dev/login/\S+`)
	var link string
	waitFor(t, 20*time.Second, "the login link", func() error {
		if link = linkRe.FindString(p.out.String()); link == "" {
			return fmt.Errorf("not printed yet")
		}
		return nil
	})
	base := link[:strings.Index(link, "/dev/")]
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	resp, err := c.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Request.URL.Path != "/d/hello" {
		t.Fatalf("link: %d at %s", resp.StatusCode, resp.Request.URL)
	}
	getJSON := func(path string, v any) error {
		resp, err := c.Get(base + path)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			return fmt.Errorf("%s: %d %s", path, resp.StatusCode, b)
		}
		return json.Unmarshal(b, v)
	}
	version := func() string {
		var d struct {
			Modules map[string]struct{ Version string }
		}
		getJSON("/api/dashboards/hello", &d)
		return d.Modules["hello"].Version
	}
	if v := version(); v != "0.1.0" {
		t.Fatalf("dashboard's module version %q", v)
	}
	waitFor(t, 20*time.Second, "the module's data", func() error {
		var f struct{ Data []map[string]any }
		if err := getJSON("/api/feeds/server/hello", &f); err != nil {
			return err
		}
		if len(f.Data) == 0 || f.Data[len(f.Data)-1]["load"] == nil {
			return fmt.Errorf("no load in %v", f.Data)
		}
		return nil
	})

	mj := filepath.Join(mod, "module.json")
	b, _ := os.ReadFile(mj)
	os.WriteFile(mj, []byte(strings.Replace(string(b), `"0.1.0"`, `"0.2.0"`, 1)), 0o644)
	waitFor(t, 20*time.Second, "the change loaded", func() error {
		if v := version(); v != "0.2.0" {
			return fmt.Errorf("version %q", v)
		}
		return nil
	})
	os.WriteFile(mj, []byte(`{"name":`), 0o644)
	waitFor(t, 20*time.Second, "the broken module.json reported", func() error {
		if !strings.Contains(p.out.String(), "didn't load") {
			return fmt.Errorf("not reported")
		}
		return nil
	})

	data := regexp.MustCompile(`unidash-dev-\d+`)
	p.cmd.Process.Signal(syscall.SIGINT)
	select {
	case <-p.done:
	case <-time.After(20 * time.Second):
		t.Fatal("still running 20 s after Ctrl-C")
	}
	m := regexp.MustCompile(`removing (\S+)`).FindStringSubmatch(p.out.String())
	if m == nil || !data.MatchString(m[1]) {
		t.Fatalf("no data folder named in:\n%s", p.out.String())
	}
	if _, err := os.Stat(m[1]); !os.IsNotExist(err) {
		t.Fatalf("%s left behind: %v", m[1], err)
	}
}
