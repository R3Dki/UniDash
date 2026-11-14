// "unidash docker-logs" follows every running container's logs for the docker module, through the
// Docker Engine API on its unix socket (Podman serves the same API), picking up containers as they
// start and keeping each one's last time so a restart doesn't repeat lines.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

func dockerLogsCmd(args []string) {
	flags := flag.NewFlagSet("docker-logs", flag.ExitOnError)
	sock := flags.String("socket", "", "the Docker or Podman API socket (default: the first of /var/run/docker.sock, $XDG_RUNTIME_DIR/podman/podman.sock and /run/podman/podman.sock that exists)")
	state := flags.String("state", os.Getenv("UNIDASH_STATE"), "folder to keep each container's last time in (containers.json)")
	since := flags.Duration("since", 0, "how far back containers seen for the first time start, like 1h")
	flags.Parse(args)
	if flags.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "usage: unidash docker-logs [-socket PATH] [-state DIR] [-since DURATION]")
		os.Exit(2)
	}
	if *sock == "" {
		paths := []string{"/var/run/docker.sock"}
		if x := os.Getenv("XDG_RUNTIME_DIR"); x != "" {
			paths = append(paths, filepath.Join(x, "podman", "podman.sock"))
		}
		for _, p := range append(paths, "/run/podman/podman.sock") {
			if _, err := os.Stat(p); err == nil {
				*sock = p
				break
			}
		}
		if *sock == "" {
			log.Fatalf("docker-logs: no Docker or Podman socket at %s; set -socket", strings.Join(paths, ", "))
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	newDockerTail(*sock, *state, time.Now().Add(-*since)).run(ctx, os.Stdout)
}

type dockerTail struct {
	c     *http.Client
	state string    // folder for containers.json; empty keeps nothing
	from  time.Time // where containers with no saved time start
	retry time.Duration

	mu        sync.Mutex
	enc       *json.Encoder
	last      map[string]time.Time // container id → time of its last line sent, kept in containers.json
	following map[string]bool      // container id → start again when it ends (it started again meanwhile)
	dirty     bool
	wg        sync.WaitGroup
}

var errNoContainer = errors.New("no such container")

func newDockerTail(sock, state string, from time.Time) *dockerTail {
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}
	return &dockerTail{c: &http.Client{Transport: &http.Transport{DialContext: dial}}, state: state, from: from,
		retry: time.Second, following: map[string]bool{}}
}

// run follows containers until ctx ends, connecting again with a growing pause when the API goes.
func (d *dockerTail) run(ctx context.Context, w io.Writer) {
	d.enc = json.NewEncoder(w)
	d.enc.SetEscapeHTML(false)
	d.load()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		delay := time.Second
		for ctx.Err() == nil {
			start := time.Now()
			err := d.watch(ctx)
			if ctx.Err() != nil {
				break
			}
			if time.Since(start) > time.Minute {
				delay = time.Second
			}
			log.Printf("docker-logs: %v (again in %s)", err, delay)
			select {
			case <-ctx.Done():
			case <-time.After(delay):
			}
			delay = min(2*delay, 30*time.Second)
		}
		d.wg.Wait()
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			d.save()
		case <-stopped:
			d.save()
			return
		}
	}
}

// watch follows the running containers and the ones that start, until the event stream ends.
func (d *dockerTail) watch(ctx context.Context) error {
	q := url.Values{"filters": {`{"type":["container"],"event":["start"]}`}}
	resp, err := d.get(ctx, "/events?"+q.Encode()) // first, so no start goes unseen
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var list []struct {
		ID    string `json:"Id"`
		State string
	}
	if err := d.getJSON(ctx, "/containers/json?all=1", &list); err != nil {
		return err
	}
	exists := map[string]bool{}
	for _, c := range list {
		exists[c.ID] = true
		if c.State == "running" {
			d.follow(ctx, c.ID)
		}
	}
	d.mu.Lock()
	for id := range d.last {
		if !exists[id] {
			delete(d.last, id) // removed: forget it
			d.dirty = true
		}
	}
	d.mu.Unlock()
	dec := json.NewDecoder(resp.Body)
	for {
		var ev struct {
			Action string
			Actor  struct{ ID string }
		}
		if err := dec.Decode(&ev); err != nil {
			return err
		}
		if ev.Action == "start" {
			d.follow(ctx, ev.Actor.ID)
		}
	}
}

// follow follows a container's logs while it runs, unless that's already happening.
func (d *dockerTail) follow(ctx context.Context, id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.following[id]; ok {
		d.following[id] = true
		return
	}
	d.following[id] = false
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		for {
			running, err := d.logs(ctx, id)
			if err != nil && ctx.Err() == nil {
				log.Printf("docker-logs: container %s: %v", id, err)
			}
			d.mu.Lock()
			again := d.following[id]
			if ctx.Err() != nil || !running && !again {
				delete(d.following, id)
				d.mu.Unlock()
				return
			}
			d.following[id] = false
			d.mu.Unlock()
			select { // its logs ended: it stopped, or the stream broke; look again in a moment
			case <-ctx.Done():
			case <-time.After(d.retry):
			}
		}
	}()
}

// logs follows a container's logs until they end, and reports whether it was running.
func (d *dockerTail) logs(ctx context.Context, id string) (bool, error) {
	var c struct {
		Name   string
		Config struct {
			Image  string
			Tty    bool
			Labels map[string]string
		}
		State struct{ Running bool }
	}
	err := d.getJSON(ctx, "/containers/"+url.PathEscape(id)+"/json", &c)
	if err == errNoContainer || err == nil && !c.State.Running {
		return false, nil
	} else if err != nil {
		return false, err
	}
	d.mu.Lock()
	since, ok := d.last[id]
	d.mu.Unlock()
	if !ok {
		since = d.from
	}
	resp, err := d.get(ctx, fmt.Sprintf("/containers/%s/logs?follow=1&stdout=1&stderr=1&timestamps=1&since=%d.%09d",
		url.PathEscape(id), since.Unix(), since.Nanosecond()))
	if err != nil {
		return true, err
	}
	defer resp.Body.Close()
	s := &dockerStream{d: d, id: id, after: since}
	for i, name := range []string{"stdin", "stdout", "stderr"} {
		s.labels[i] = map[string]string{"stream": name}
		for k, v := range map[string]string{"container": strings.TrimPrefix(c.Name, "/"), "image": c.Config.Image,
			"compose_project": c.Config.Labels["com.docker.compose.project"], "compose_service": c.Config.Labels["com.docker.compose.service"]} {
			if v != "" {
				s.labels[i][k] = v
			}
		}
	}
	if c.Config.Tty {
		err = s.plain(resp.Body)
	} else {
		err = s.frames(resp.Body)
	}
	if err == io.EOF || ctx.Err() != nil {
		err = nil
	}
	return true, err
}

// dockerStream turns one container's log stream into entries. Each message starts with its time;
// a long line comes as several messages with no newline but the last, each with its own time.
type dockerStream struct {
	d      *dockerTail
	id     string
	after  time.Time // lines up to this time were sent before (since includes it)
	labels [3]map[string]string
	at     [3]time.Time // per stream: the time of the line being joined
	buf    [3][]byte
	open   [3]bool
}

// frames reads a stream without a TTY: each message has an 8-byte header with its stream and size.
func (s *dockerStream) frames(r io.Reader) error {
	br := bufio.NewReader(r)
	var hdr [8]byte
	var msg []byte
	for {
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			return err
		}
		n := binary.BigEndian.Uint32(hdr[4:])
		if hdr[0] > 2 || n > 2*maxTailLine {
			return fmt.Errorf("bad log stream header % x", hdr)
		}
		if cap(msg) < int(n) {
			msg = make([]byte, n)
		}
		msg = msg[:n]
		if _, err := io.ReadFull(br, msg); err != nil {
			return err
		}
		s.message(int(hdr[0]), msg)
	}
}

// plain reads a TTY's stream, which has no headers: everything is stdout.
// shortcut: a TTY line over 16 KB, which Docker splits, keeps the times of its later pieces in the text.
func (s *dockerStream) plain(r io.Reader) error {
	br := bufio.NewReader(r)
	var line []byte
	for {
		var err error
		line, _, err = readLine(br, line[:0])
		if len(line) > 0 {
			s.message(1, line)
		}
		if err != nil {
			return err
		}
	}
}

// message handles a message from one stream: lines of "TIME text".
func (s *dockerStream) message(stream int, data []byte) {
	for len(data) > 0 {
		part, rest, whole := bytes.Cut(data, []byte{'\n'})
		data = rest
		at := time.Time{}
		if ts, text, ok := bytes.Cut(part, []byte{' '}); ok {
			if t, err := time.Parse(time.RFC3339Nano, string(ts)); err == nil {
				at, part = t, text
			}
		}
		if !s.open[stream] {
			s.at[stream], s.open[stream] = at, true
			if at.IsZero() {
				s.at[stream] = time.Now()
			}
		}
		s.buf[stream] = append(s.buf[stream], part[:min(len(part), max(0, maxTailLine-len(s.buf[stream])))]...)
		if whole {
			s.send(stream)
		}
	}
}

func (s *dockerStream) send(stream int) {
	line, at := string(bytes.TrimSuffix(s.buf[stream], []byte{'\r'})), s.at[stream]
	s.buf[stream], s.open[stream] = s.buf[stream][:0], false
	if !at.After(s.after) {
		return // sent before
	}
	d := s.d
	d.mu.Lock()
	defer d.mu.Unlock()
	d.enc.Encode(sourceEntry{TS: at.Format(time.RFC3339Nano), Line: line, Labels: s.labels[stream]})
	if at.After(d.last[s.id]) {
		d.last[s.id], d.dirty = at, true
	}
}

func (d *dockerTail) get(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", "http://docker"+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := d.c.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errNoContainer
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	return nil, fmt.Errorf("%s: %s %s", path, resp.Status, bytes.TrimSpace(b))
}

func (d *dockerTail) getJSON(ctx context.Context, path string, v any) error {
	resp, err := d.get(ctx, path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(v)
}

func (d *dockerTail) load() {
	d.last = map[string]time.Time{}
	if d.state == "" {
		return
	}
	b, err := os.ReadFile(filepath.Join(d.state, "containers.json"))
	if err == nil {
		err = json.Unmarshal(b, &d.last)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("docker-logs: containers.json: %v", err)
		d.last = map[string]time.Time{}
	}
}

func (d *dockerTail) save() {
	d.mu.Lock()
	if d.state == "" || !d.dirty {
		d.mu.Unlock()
		return
	}
	b, _ := json.Marshal(d.last)
	d.dirty = false
	d.mu.Unlock()
	if err := writeAtomic(filepath.Join(d.state, "containers.json"), b); err != nil {
		log.Printf("docker-logs: %v", err)
		d.mu.Lock()
		d.dirty = true
		d.mu.Unlock()
	}
}
