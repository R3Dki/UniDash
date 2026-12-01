package unidash

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Syslog has no authentication: restrict who can send by firewall or listen address.

var (
	rcvFacilities = [...]string{"kern", "user", "mail", "daemon", "auth", "syslog", "lpr", "news", "uucp", "cron",
		"authpriv", "ftp", "ntp", "security", "console", "solaris-cron",
		"local0", "local1", "local2", "local3", "local4", "local5", "local6", "local7"}
	rcvSeverities = [...]string{"emerg", "alert", "crit", "err", "warning", "notice", "info", "debug"}
)

// rcvUDP hands each packet on pc to take (syslog, Jaeger's agent ports) until ctx ends.
func rcvUDP(ctx context.Context, pc net.PacketConn, take func(pkt []byte, from net.Addr)) error {
	stop := context.AfterFunc(ctx, func() { pc.Close() })
	defer stop()
	if u, ok := pc.(*net.UDPConn); ok {
		u.SetReadBuffer(4 << 20) // rides out bursts
	}
	buf := make([]byte, 65536)
	for {
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		take(buf[:n], addr)
	}
}

func rcvTCP(ctx context.Context, ln net.Listener, c rcvConfig, out *rcvOut) error {
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	sem := make(chan struct{}, rcvMaxConns)
	var mu sync.Mutex
	hosts := map[string]int{} // connections from each address, held to rcvLimits.HostConns
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, net.ErrClosed) {
				return err
			}
			time.Sleep(50 * time.Millisecond) // out of file descriptors, say
			continue
		}
		from := rcvHost(conn.RemoteAddr())
		mu.Lock()
		full := hosts[from] >= rcvLim().HostConns
		if !full {
			hosts[from]++
		}
		mu.Unlock()
		if full {
			conn.Close()
			continue
		}
		select {
		case sem <- struct{}{}:
		default:
			conn.Close()
			mu.Lock()
			hosts[from]--
			mu.Unlock()
			continue
		}
		wg.Go(func() {
			defer func() {
				<-sem
				mu.Lock()
				if hosts[from]--; hosts[from] == 0 {
					delete(hosts, from)
				}
				mu.Unlock()
			}()
			defer conn.Close()
			stop := context.AfterFunc(ctx, func() { conn.Close() })
			defer stop()
			br := bufio.NewReaderSize(conn, 64<<10)
			for {
				// Each message, and the TLS handshake before the first, comes within the idle time, or the sender
				// is let go: idle ones would keep others out.
				conn.SetReadDeadline(time.Now().Add(rcvLim().Idle))
				msg, err := rcvFrame(br)
				if len(msg) > 0 {
					out.emit([]rcvEntry{c.syslog(string(msg), from, time.Now())})
				}
				if err != nil {
					return
				}
			}
		})
	}
}

// rcvFrame reads one message from a syslog TCP stream: octet counted ("57 <34>1 ...", RFC 6587)
// or ended by a newline.
func rcvFrame(br *bufio.Reader) ([]byte, error) {
	b, err := br.Peek(1)
	if err != nil {
		return nil, err
	}
	if b[0] < '1' || b[0] > '9' {
		return rcvReadLine(br, rcvMaxLine)
	}
	s, err := br.ReadSlice(' ')
	if err != nil {
		return nil, err
	}
	head := append([]byte{}, s...) // s is only good until the next read
	n, err := strconv.Atoi(string(head[:len(head)-1]))
	if next, _ := br.Peek(1); err != nil || len(next) == 0 || next[0] != '<' { // a newline-framed line that starts with a digit
		rest, err := rcvReadLine(br, rcvMaxLine-len(head))
		return append(head, rest...), err
	}
	if n > rcvMaxLine {
		return nil, errors.New("octet count over the longest line")
	}
	msg, err := io.ReadAll(io.LimitReader(br, int64(n))) // grown as it comes, not the count the sender claims
	if err == nil && len(msg) < n {
		err = io.ErrUnexpectedEOF
	}
	return bytes.TrimRight(msg, "\r\n\x00"), err
}

// rcvReadLine reads up to a newline, keeping at most max bytes of the line.
func rcvReadLine(br *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := br.ReadSlice('\n')
		line = append(line, chunk[:min(len(chunk), max-len(line))]...)
		if err != bufio.ErrBufferFull {
			return bytes.TrimRight(line, "\r\n\x00"), err
		}
	}
}

func rcvHost(a net.Addr) string {
	if h, _, err := net.SplitHostPort(a.String()); err == nil {
		return h
	}
	return a.String()
}

// syslog reads one message: RFC 5424, RFC 3164 (BSD), or else the message as it is, from the
// sender's address. now dates BSD messages, which have no year.
func (c *rcvConfig) syslog(msg, from string, now time.Time) rcvEntry {
	e := rcvEntry{Line: msg, Labels: map[string]string{"host": from}, Fields: map[string]any{}}
	if pri, rest, ok := rcvPRI(msg); ok {
		e.Level, e.Labels["facility"] = rcvSeverities[pri%8], rcvFacilities[pri/8]
		if len(rest) > 1 && rest[0] >= '1' && rest[0] <= '9' && rest[1] == ' ' {
			rcv5424(&e, rest[2:])
		} else {
			rcv3164(&e, rest, now)
		}
	}
	c.keep(&e)
	return e
}

// rcvPRI reads "<PRI>" at the start of msg.
func rcvPRI(msg string) (int, string, bool) {
	end := strings.IndexByte(msg, '>')
	if len(msg) < 3 || msg[0] != '<' || end < 2 || end > 4 {
		return 0, "", false
	}
	pri, err := strconv.Atoi(msg[1:end])
	if err != nil || pri < 0 || pri > 191 {
		return 0, "", false
	}
	return pri, msg[end+1:], true
}

// rcv5424 reads what follows "<PRI>1 ": TIMESTAMP HOSTNAME APP-NAME PROCID MSGID SD [MSG].
func rcv5424(e *rcvEntry, s string) {
	word := func() string {
		w, rest, _ := strings.Cut(s, " ")
		s = rest
		return w
	}
	ts, host, app, procid, msgid := word(), word(), word(), word(), word()
	if _, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		e.TS = ts
	}
	for k, v := range map[string]string{"host": host, "app": app} {
		if v != "-" && v != "" {
			e.Labels[k] = v
		}
	}
	for k, v := range map[string]string{"pid": procid, "msgid": msgid} {
		if v != "-" && v != "" {
			e.Fields[k] = v
		}
	}
	if strings.HasPrefix(s, "-") {
		s = s[1:]
	} else {
		s = rcvSD(s, e.Fields)
	}
	// rsyslog keeps the space after a BSD message's tag in MSG, so ones it forwards have two
	e.Line = strings.TrimPrefix(strings.TrimLeft(s, " "), "\ufeff")
}

// rcvSD reads RFC 5424 structured data, [id name="value" ...]..., into f as "sd.<id>.<name>", and
// returns what follows it.
func rcvSD(s string, f map[string]any) string {
	for len(s) > 0 && s[0] == '[' {
		i := strings.IndexAny(s, " ]")
		if i < 0 {
			return s
		}
		id := s[1:i]
		s = s[i:]
		for len(s) > 0 && s[0] == ' ' {
			eq := strings.Index(s, `="`)
			if eq < 0 {
				return s
			}
			name, val := s[1:eq], []byte{}
			j := eq + 2
			for ; j < len(s) && s[j] != '"'; j++ {
				if s[j] == '\\' && j+1 < len(s) && strings.IndexByte(`"\]`, s[j+1]) >= 0 {
					j++
				}
				val = append(val, s[j])
			}
			if j >= len(s) {
				return s
			}
			f["sd."+id+"."+name] = string(val)
			s = s[j+1:]
		}
		if len(s) == 0 || s[0] != ']' {
			return s
		}
		s = s[1:]
	}
	return s
}

// rcv3164 reads what follows "<PRI>": TIMESTAMP [HOSTNAME] TAG[pid]: MSG. Without a time it
// can read, the rest is the line.
func rcv3164(e *rcvEntry, s string, now time.Time) {
	t, rest, ok := rcv3164Time(s, now)
	if !ok {
		e.Line = s
		return
	}
	e.TS, s = t.Format(time.RFC3339Nano), rest
	// The hostname, unless the next word is already the tag: many devices leave it out.
	if w, after, _ := strings.Cut(s, " "); w != "" && !strings.HasSuffix(w, ":") && !strings.Contains(w, "[") {
		e.Labels["host"], s = w, after
	}
	if i := strings.IndexAny(s, "[: "); i > 0 && i <= 48 && s[i] != ' ' {
		tag, rest := s[:i], s[i:]
		if rest[0] == '[' {
			j := strings.IndexByte(rest, ']')
			if j < 0 {
				e.Line = s
				return
			}
			e.Fields["pid"], rest = rest[1:j], rest[j+1:]
		}
		e.Labels["app"], s = tag, strings.TrimPrefix(strings.TrimPrefix(rest, ":"), " ")
	}
	e.Line = s
}

// rcv3164Time reads a BSD time, "Nov  4 10:00:00" (optionally with a fraction, a year before
// the clock, or Cisco's "*" and ":"), or an RFC 3339 one. A time without a year is in the current
// year, or the last one if that would be over a day ahead; one without a zone is local.
func rcv3164Time(s string, now time.Time) (time.Time, string, bool) {
	if w, rest, _ := strings.Cut(s, " "); len(w) >= 20 && w[4] == '-' {
		t, err := time.Parse(time.RFC3339Nano, w)
		return t, rest, err == nil
	}
	word := func() string {
		w, rest, _ := strings.Cut(strings.TrimLeft(s, " "), " ")
		s = rest
		return w
	}
	mon, day, clock := strings.TrimLeft(word(), "*."), word(), word()
	year := -1
	if y, err := strconv.Atoi(clock); err == nil && len(clock) == 4 {
		year, clock = y, word()
	}
	t, err := time.ParseInLocation("Jan 2 15:04:05", mon+" "+day+" "+strings.TrimSuffix(clock, ":"), time.Local)
	if err != nil {
		return t, "", false
	}
	at := func(y int) time.Time {
		return time.Date(y, t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.Local)
	}
	if year >= 0 {
		return at(year), s, true
	}
	if t = at(now.Year()); t.After(now.Add(24 * time.Hour)) {
		t = at(now.Year() - 1)
	}
	return t, s, true
}

// rcvTestSyslog sends the test line to a syslog receiver at addr, over TCP (UDP wouldn't say if nothing listens), in
// RFC 5424 from the app unidash.
func rcvTestSyslog(addr, _ string) error {
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	host, _ := os.Hostname()
	_, err = fmt.Fprintf(conn, "<14>1 %s %s unidash %d - - %s\n", time.Now().UTC().Format(time.RFC3339Nano), cmp.Or(host, "-"), os.Getpid(), rcvTestLine)
	return err
}
