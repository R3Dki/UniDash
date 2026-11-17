//go:build linux

package test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// rcvEntry is an entry as `unidash receive` prints it.
type rcvEntry struct {
	TS     string            `json:"ts,omitempty"`
	Line   string            `json:"line"`
	Level  string            `json:"level,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
	Fields map[string]any    `json:"fields,omitempty"`
}

// TestReceiveSyslogReal runs `unidash receive syslog` and sends to it with util-linux logger, and through an
// unprivileged rsyslogd forwarding with omfwd, and checks what it prints.
func TestReceiveSyslogReal(t *testing.T) {
	if os.Getenv("UNIDASH_TEST_SYSLOG") != "1" {
		t.Skip("set UNIDASH_TEST_SYSLOG=1 to test with logger and rsyslogd")
	}
	bin := unidashBin(t)
	// serve runs `unidash receive syslog` on a port free for both UDP and TCP, with the syslog module's labels.
	serve := func(t *testing.T) (string, *e2eLog) {
		t.Helper()
		var port string
		for range 20 {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			pc, err := net.ListenPacket("udp", ln.Addr().String())
			ln.Close()
			if err == nil {
				pc.Close()
				_, port, _ = net.SplitHostPort(ln.Addr().String())
				break
			}
		}
		if port == "" {
			t.Fatal("no port free for UDP and TCP")
		}
		out, logs := &e2eLog{}, &e2eLog{}
		cmd := exec.Command(bin, "receive", "syslog", "-listen", "127.0.0.1:"+port, "-labels", "host,app,facility")
		cmd.Stdout, cmd.Stderr = out, logs
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		t.Cleanup(func() {
			cmd.Process.Signal(syscall.SIGTERM)
			if err := <-done; err != nil {
				t.Errorf("receive syslog: %v\n%s", err, logs.String())
			}
		})
		waitFor(t, 10*time.Second, "the receiver listening", func() error { // on TCP, then at once on UDP
			select {
			case err := <-done:
				t.Fatalf("receive syslog stopped: %v\n%s", err, logs.String())
			default:
			}
			c, err := net.Dial("tcp", "127.0.0.1:"+port)
			if err == nil {
				c.Close()
			}
			return err
		})
		return port, out
	}
	entries := func(t *testing.T, out *e2eLog) map[string]rcvEntry {
		t.Helper()
		got := map[string]rcvEntry{}
		text := out.String()
		text = text[:strings.LastIndexByte(text, '\n')+1] // a last line still coming waits
		for _, l := range strings.Split(strings.TrimSpace(text), "\n") {
			var e rcvEntry
			if l != "" && json.Unmarshal([]byte(l), &e) != nil {
				t.Fatalf("bad entry %q", l)
			}
			got[strings.Fields(e.Line + " ?")[0]] = e // by the message's first word
		}
		return got
	}
	host, _ := os.Hostname()
	short, _, _ := strings.Cut(host, ".")
	_, offset := time.Now().Zone()
	// want is what one message should print. Its line starts with a word naming it.
	type want struct {
		line, level, facility, host, app string
		fields                           map[string]any
	}
	check := func(t *testing.T, got map[string]rcvEntry, w want) {
		t.Helper()
		name := strings.Fields(w.line)[0]
		e, ok := got[name]
		if !ok {
			t.Errorf("%s: nothing came", name)
			return
		}
		if e.Line != w.line {
			t.Errorf("%s: line %.80q (%d bytes), want %.80q (%d bytes)", name, e.Line, len(e.Line), w.line, len(w.line))
		}
		at, err := time.Parse(time.RFC3339Nano, e.TS)
		if _, off := at.Zone(); err != nil || off != offset || time.Since(at).Abs() > time.Minute {
			t.Errorf("%s: time %q, want now in the local zone", name, e.TS)
		}
		labels := map[string]string{"host": w.host, "facility": w.facility}
		if w.app != "" {
			labels["app"] = w.app
		}
		if jsonT(t, e.Labels) != jsonT(t, labels) || e.Level != w.level {
			t.Errorf("%s: level %q labels %v, want %q %v", name, e.Level, e.Labels, w.level, labels)
		}
		for k := range e.Fields {
			if strings.HasPrefix(k, "sd.timeQuality.") {
				delete(e.Fields, k) // logger's own
			}
		}
		if len(e.Fields) == 0 {
			e.Fields = nil
		}
		if jsonT(t, e.Fields) != jsonT(t, w.fields) {
			t.Errorf("%s: fields %v, want %v", name, e.Fields, w.fields)
		}
	}
	type F = map[string]any
	uni := "ünïcode ✓ 日本語 ½"
	long := func(name string, n int) string {
		return name + " " + strings.Repeat("x", n-len(name)-len(" é end")) + "é end"
	}

	t.Run("logger", func(t *testing.T) {
		if _, err := exec.LookPath("logger"); err != nil {
			t.Skip("no logger")
		}
		port, out := serve(t)
		pid := strconv.Itoa(os.Getpid())
		msgs := []struct {
			args []string
			want want
		}{
			{[]string{"--rfc5424", "-d", "-p", "local3.warning", "-t", "my.app", "--id=" + pid, "--msgid", "ID47",
				"--sd-id", "ex@32473", "--sd-param", `k="say \"hi\" \]"`, "--sd-param", `u="` + uni + `"`},
				want{"udp5424 " + uni, "warning", "local3", host, "my.app", F{"pid": pid, "msgid": "ID47", "sd.ex@32473.k": `say "hi" ]`, "sd.ex@32473.u": uni}}},
			{[]string{"--rfc5424", "-T", "-p", "auth.err", "-t", "su", "--sd-id", "origin", "--sd-param", `ip="10.0.0.1"`},
				want{"tcp5424 newline-framed", "err", "auth", host, "su", F{"sd.origin.ip": "10.0.0.1"}}},
			{[]string{"--rfc5424", "-T", "--octet-count", "-p", "daemon.notice", "-t", "octet", "--msgid", "M1"},
				want{"tcp5424counted with\ttab", "notice", "daemon", host, "octet", F{"msgid": "M1"}}},
			{[]string{"--rfc5424", "-d", "-S", "70000", "-p", "user.info", "-t", "big"},
				want{long("udp5424long", 60000), "info", "user", host, "big", nil}},
			{[]string{"--rfc5424", "-T", "--octet-count", "-S", "300000", "-p", "user.info", "-t", "big"},
				want{long("tcp5424long", 200000), "info", "user", host, "big", nil}},
			{[]string{"--rfc5424", "-T", "-S", "300000", "-p", "user.info", "-t", "big"},
				want{long("tcp5424longlf", 200000), "info", "user", host, "big", nil}},
			{[]string{"--rfc3164", "-d", "-p", "mail.crit", "-t", "postfix/smtpd", "--id=" + pid},
				want{"udp3164 " + uni, "crit", "mail", short, "postfix/smtpd", F{"pid": pid}}},
			{[]string{"--rfc3164", "-T", "-p", "local7.debug", "-t", "cron"},
				want{"tcp3164 plain", "debug", "local7", short, "cron", nil}},
			{[]string{"--rfc3164", "-T", "-S", "100000", "-p", "security.alert", "-t", "fw"},
				want{long("tcp3164long", 50000), "alert", "auth", short, "fw", nil}}, // security is auth's old name
		}
		for _, m := range msgs {
			cmd := exec.Command("logger", append([]string{"-n", "127.0.0.1", "-P", port}, m.args...)...)
			cmd.Stdin = strings.NewReader(m.want.line + "\n") // a long one is over the longest argument
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("logger %v: %v %s", m.args, err, b)
			}
		}
		waitForT(t, "every message", func() bool { return len(entries(t, out)) >= len(msgs) })
		got := entries(t, out)
		for _, m := range msgs {
			check(t, got, m.want)
		}
	})

	t.Run("rsyslog", func(t *testing.T) {
		if _, err := exec.LookPath("rsyslogd"); err != nil {
			t.Skip("no rsyslogd")
		}
		counted, outCounted := serve(t)
		udp, outUDP := serve(t)
		tcp, outTCP := serve(t)
		dir := t.TempDir()
		os.Mkdir(filepath.Join(dir, "work"), 0o700)
		conf := fmt.Sprintf(`global(workDirectory="%[1]s/work" maxMessageSize="64k")
module(load="imtcp")
input(type="imtcp" address="127.0.0.1" port="0" listenPortFileName="%[1]s/port")
*.* action(type="omfwd" target="127.0.0.1" port="%[2]s" protocol="tcp" template="RSYSLOG_SyslogProtocol23Format" TCP_Framing="octet-counted")
*.* @127.0.0.1:%[3]s
*.* @@127.0.0.1:%[4]s
`, dir, counted, udp, tcp)
		os.WriteFile(filepath.Join(dir, "rsyslog.conf"), []byte(conf), 0o600)
		ctx, cancel := context.WithCancel(context.Background())
		var stderr strings.Builder
		cmd := exec.CommandContext(ctx, "rsyslogd", "-n", "-f", filepath.Join(dir, "rsyslog.conf"), "-i", filepath.Join(dir, "pid"))
		cmd.Stdout, cmd.Stderr = &stderr, &stderr
		if err := cmd.Start(); err != nil {
			t.Skipf("rsyslogd can't run here: %v", err)
		}
		exited := make(chan struct{})
		go func() { cmd.Wait(); close(exited) }()
		defer func() { cancel(); <-exited }()
		var port []byte
		for end := time.Now().Add(10 * time.Second); len(port) == 0; time.Sleep(50 * time.Millisecond) {
			port, _ = os.ReadFile(filepath.Join(dir, "port"))
			select {
			case <-exited:
				t.Skipf("rsyslogd can't run here: %s", stderr.String())
			default:
			}
			if time.Now().After(end) {
				t.Skipf("rsyslogd didn't start listening: %s", stderr.String())
			}
		}
		send := func(line string, args ...string) {
			cmd := exec.Command("logger", append([]string{"-n", "127.0.0.1", "-P", strings.TrimSpace(string(port)), "-T", "--octet-count", "-S", "70000"}, args...)...)
			cmd.Stdin = strings.NewReader(line + "\n")
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("logger %v: %v %s", args, err, b)
			}
		}
		send("rs5424 "+uni, "--rfc5424", "-p", "local4.notice", "-t", "evntslog", "--id=4242", "--msgid", "ID47",
			"--sd-id", "exampleSDID@32473", "--sd-param", `eventSource="App ✓"`)
		send("rs3164 Failed password for root", "--rfc3164", "-p", "authpriv.warning", "-t", "sshd", "--id=77")
		// With a procid: rsyslog's BSD-like format gives "big rslong..." for an RFC 5424 message without one.
		send(long("rslong", 30000), "--rfc5424", "-p", "local0.err", "-t", "big", "--id=9")

		for _, c := range []struct {
			name string
			out  *e2eLog
			sd   bool // RFC 5424 forwarded as it is; otherwise rsyslog's BSD-like forward format
		}{{"tcp octet-counted", outCounted, true}, {"udp", outUDP, false}, {"tcp", outTCP, false}} {
			t.Run(c.name, func(t *testing.T) {
				waitForT(t, "three messages", func() bool { return len(entries(t, c.out)) >= 3 })
				got := entries(t, c.out)
				w5424 := want{"rs5424 " + uni, "notice", "local4", host, "evntslog", F{"pid": "4242"}}
				if c.sd {
					w5424.fields = F{"pid": "4242", "msgid": "ID47", "sd.exampleSDID@32473.eventSource": "App ✓"}
				}
				check(t, got, w5424)
				check(t, got, want{"rs3164 Failed password for root", "warning", "authpriv", short, "sshd", F{"pid": "77"}})
				check(t, got, want{long("rslong", 30000), "err", "local0", host, "big", F{"pid": "9"}})
			})
		}
	})
}

func jsonT(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func waitForT(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}
