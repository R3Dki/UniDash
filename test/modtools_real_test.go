//go:build linux

package test

// unidash module check and module test on UniDash-Modules' modules, as an author or CI runs them: the built binary
// checks copies of every module, then tests system, power, scheduler, probe (against a local web server), load (a
// short run against it, started by its action) and syslog (lines sent to it over UDP while it runs), each with a
// test.json written here, and draws their previews. It needs UniDash-Modules beside this repo (or
// UNIDASH_TEST_MODULES).
// Run: UNIDASH_TEST_MODTOOLS=1 go test -p 1 -run TestModuleToolsReal ./test/

import (
	"context"
	"fmt"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestModuleToolsReal(t *testing.T) {
	if os.Getenv("UNIDASH_TEST_MODTOOLS") != "1" {
		t.Skip("set UNIDASH_TEST_MODTOOLS=1 to run")
	}
	bin := unidashBin(t)
	work := t.TempDir()
	if err := os.CopyFS(work, os.DirFS(modulesDir())); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(work)
	args := []string{"module", "check"}
	for _, e := range entries {
		if e.IsDir() {
			args = append(args, e.Name())
		}
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = work
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "system: ok") {
		t.Fatalf("module check: %v\n%s", err, out)
	}

	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }))
	defer web.Close()
	syslogPort := freeUDPPort(t)
	tests := []struct{ id, cases, flags string }{
		{"system", `{"name": "reads the machine", "role": "agent", "settings": {"every": "1"}, "expect": {"fields": ["cpu", "mem", "disk", "load.0", "uptime"], "match": {"host": "."}}}`, ""},
		{"power", `{"name": "on", "role": "agent", "expect": {"values": {"online": true}}},
			{"name": "can't wake itself", "role": "agent", "action": "wake", "expect": {"error": "can't wake itself"}}`, "-role agent"},
		{"scheduler", `{"name": "no rules yet", "expect": {"values": {"problem": ""}, "fields": ["rules", "history"]}}`, ""},
		{"probe", fmt.Sprintf(`{"name": "web is up", "settings": {"checks": "web: %s/"}, "expect": {"values": {"check": "web", "up": 1}}}`, web.URL), ""},
		{"load", fmt.Sprintf(`{"name": "a short run passes", "action": "start", "for": "30s",
			"args": {"scenario": "{\"vus\": 2, \"duration\": 2, \"requests\": [{\"url\": \"%s/\"}]}"},
			"expect": {"values": {"state": "passed", "passed": true}, "output": "Started"}}`, web.URL), ""},
		{"syslog", fmt.Sprintf(`{"name": "takes a line", "settings": {"listen": "127.0.0.1:%d"}, "for": "20s",
			"expect": {"match": {"line": "hello from module test"}, "values": {"labels.app": "modtest"}}}`, syslogPort), fmt.Sprintf("-settings listen=127.0.0.1:%d", syslogPort)},
	}
	for _, tc := range tests {
		t.Run(tc.id, func(t *testing.T) {
			dir := filepath.Join(work, tc.id)
			if err := os.WriteFile(filepath.Join(dir, "test.json"), []byte(`{"cases": [`+tc.cases+`]}`), 0o644); err != nil {
				t.Fatal(err)
			}
			preview := filepath.Join(work, tc.id+".png")
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			args := append([]string{"module", "test", dir, "-for", "3s", "-preview", preview}, strings.Fields(tc.flags)...)
			cmd := exec.CommandContext(ctx, bin, args...)
			cmd.Dir = work
			if tc.id == "syslog" { // lines arrive while it runs
				go sendSyslog(ctx, syslogPort)
			}
			out, err := cmd.CombinedOutput()
			if err != nil || strings.Contains(string(out), "FAIL") || !strings.Contains(string(out), "\nok    ") {
				t.Fatalf("module test %s: %v\n%s", tc.id, err, out)
			}
			f, err := os.Open(preview)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := png.Decode(f); err != nil {
				t.Errorf("preview: %v", err)
			}
		})
	}
}

func freeUDPPort(t *testing.T) int {
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}

// sendSyslog sends an RFC 5424 line to the port every 200 ms until ctx ends.
func sendSyslog(ctx context.Context, port int) {
	c, err := net.Dial("udp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return
	}
	defer c.Close()
	for ctx.Err() == nil {
		c.Write([]byte("<14>1 2026-11-17T10:00:00Z myhost modtest - - - hello from module test"))
		time.Sleep(200 * time.Millisecond)
	}
}
