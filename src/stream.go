package unidash

// The live stream lets a module (or anything with a token or login) follow feeds as they change,
// the way a dashboard in the browser does, instead of asking again and again.

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"
)

// stream sends the feeds in ?feeds= (comma separated; "*/<module>" is that module on every
// machine) as they change, one JSON object per line: {"f":feed,"m":module,"d":message} for data
// and {"f","m","off","e"} when a feed goes offline or starts or stops failing. It starts with what
// each feed has kept. Empty lines are heartbeats. A reader too slow to keep up loses the oldest
// lines and gets {"dropped":n}.
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	var feeds []*feed
	var modules []string
	org := s.orgOf(r) // its organization's feeds (orgs.go); 0, the server itself: every one's
	for _, id := range strings.Split(r.URL.Query().Get("feeds"), ",") {
		id = strings.TrimSpace(id)
		src, name, _ := strings.Cut(id, "/")
		mod := s.moduleOf(id)
		switch {
		case id == "":
			continue
		case !validFeed(id) || mod == "":
			http.Error(w, fmt.Sprintf("unknown feed %q", id), http.StatusBadRequest)
			return
		case !s.allowed(r, id, ""):
			http.Error(w, "not allowed to read "+id, http.StatusForbidden)
			return
		case src == "*":
			if !slices.Contains(modules, name) {
				modules = append(modules, name)
			}
		default:
			if f := s.hub.ensureIn(org, id, mod, src != "server"); !slices.Contains(feeds, f) {
				feeds = append(feeds, f)
			}
		}
	}
	if len(feeds)+len(modules) == 0 {
		http.Error(w, "give the feeds to follow: ?feeds=desk/system,*/logs", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	c := newClient(max(16<<20, 2*s.rule().MaxMessage))
	c.org = org
	s.hub.subscribe(c, "\x00stream", feeds, modules) // not a dashboard slug, so no dashboard reload reaches it
	defer s.hub.unsubscribe(c)

	rc := http.NewResponseController(w)
	bw := bufio.NewWriterSize(w, 64<<10)
	beat := time.NewTicker(15 * time.Second)
	defer beat.Stop()
	w.WriteHeader(http.StatusOK)
	for {
		rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
		frames, dropped := c.take()
		for _, f := range frames { // "data: <json>\n\n" → "<json>\n"
			if b, ok := strings.CutPrefix(string(f), "data: "); ok {
				bw.WriteString(strings.TrimRight(b, "\n"))
				bw.WriteByte('\n')
			}
		}
		if dropped > 0 {
			fmt.Fprintf(bw, "{\"dropped\":%d}\n", dropped)
		}
		if bw.Flush() != nil || rc.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		case <-c.wake:
		case <-beat.C:
			bw.WriteByte('\n')
		}
	}
}

// watchCmd prints the live stream of the given feeds on stdout, one JSON object per line, and
// reconnects when the connection drops (starting again with each feed's current data). It's for
// module scripts: it reads $UNIDASH_URL and $UNIDASH_TOKEN.
func watchCmd(args []string) {
	if len(args) == 0 {
		usage()
	}
	base, token := os.Getenv("UNIDASH_URL"), os.Getenv("UNIDASH_TOKEN")
	if base == "" || token == "" {
		log.Fatal("unidash watch runs inside a module: it needs UNIDASH_URL and UNIDASH_TOKEN")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	u := base + "/api/stream?feeds=" + url.QueryEscape(strings.Join(args, ","))
	out := bufio.NewWriter(os.Stdout)
	delay := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := follow(ctx, u, token, out)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			delay = time.Second
		}
		log.Printf("watch: %v (again in %s)", err, delay)
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
		delay = min(2*delay, 30*time.Second)
	}
}

func follow(ctx context.Context, u, token string, out *bufio.Writer) error {
	req, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		err := fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusForbidden {
			log.Fatal(err) // asking again won't help
		}
		return err
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 80<<20)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue // heartbeat
		}
		out.Write(sc.Bytes())
		out.WriteByte('\n')
		if err := out.Flush(); err != nil {
			os.Exit(0) // whoever read stdout is gone
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}
