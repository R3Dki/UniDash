package unidash

// How an agent stops: it tells the server why (the machine shutting down or rebooting, the agent
// restarting, or just stopping) before its connection closes, and how it moves from plain HTTP to
// the server's HTTPS.

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// statuses are the agent module's "status" values for each reason to stop.
var statuses = map[string]string{"shutdown": "shutting down", "reboot": "rebooting", "restart": "agent restarting", "stop": "agent stopping"}

// stopReason asks systemd why the agent is being stopped: a queued poweroff or reboot means the
// machine is going down, a restart job for the agent's own unit means it comes right back.
func stopReason() string {
	out, err := exec.Command("systemctl", "list-jobs", "--no-legend").Output()
	if err != nil {
		log.Printf("can't tell why the agent is stopping: systemctl: %v", err)
		return "stop"
	}
	unit, restart := ownUnit(), false
	for line := range strings.Lines(string(out)) {
		f := strings.Fields(line) // job id, unit, type, state
		if len(f) < 3 {
			continue
		}
		switch f[1] {
		case "poweroff.target", "halt.target":
			return "shutdown"
		case "reboot.target", "kexec.target", "soft-reboot.target":
			return "reboot"
		case unit:
			restart = restart || f[2] == "restart"
		}
	}
	if restart && unit != "" {
		return "restart"
	}
	return "stop"
}

// ownUnit returns the systemd service this process runs in, from its cgroup, or "".
func ownUnit() string {
	b, _ := os.ReadFile("/proc/self/cgroup")
	for line := range strings.Lines(string(b)) {
		if name := filepath.Base(strings.TrimSpace(line)); strings.HasSuffix(name, ".service") {
			return name
		}
	}
	return ""
}

// leave tells the server the agent is going and why: a last message of the agent module with the
// status, then the goodbye. Both before the streams close, so the server logs the reason rather
// than a lost connection.
func (a *agent) leave(reason string) {
	if a.online.Load() {
		a.status.Store(statuses[reason])
		keys := a.selected()
		if !slices.Contains(keys, "status") {
			keys = append(slices.Clone(keys), "status")
		}
		b, _ := json.Marshal(a.info(keys))
		a.send(a.ctx, frame("agent", b))
		// shortcut: waits for the queue to empty plus a moment for the flush, rather than an acknowledgement
		for end := time.Now().Add(time.Second); len(a.out) > 0 && time.Now().Before(end); {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	body, _ := json.Marshal(map[string]string{"reason": reason})
	if resp, err := a.request(ctx, a.target(), "/api/agent/bye", strings.NewReader(string(body))); err == nil {
		resp.Body.Close()
	}
}

// savedServer is where an agent moved to: the server's HTTPS address and key pin, remembered in the
// state directory, for as long as the configured address is still From.
type savedServer struct {
	From string `json:"from"`
	URL  string `json:"url"`
	Pin  string `json:"pin"`
}

func stateDir() string {
	dir, _, _ := strings.Cut(os.Getenv("STATE_DIRECTORY"), ":") // set by systemd's StateDirectory=
	return dir
}

// savedServers reads server.json: a list of moves, one per configured address, or the single move
// earlier agents saved.
func savedServers() ([]savedServer, error) {
	b, err := os.ReadFile(filepath.Join(stateDir(), "server.json"))
	if err != nil {
		return nil, err
	}
	var list []savedServer
	if err := json.Unmarshal(b, &list); err != nil {
		var one savedServer
		if json.Unmarshal(b, &one) != nil {
			return nil, err
		}
		list = []savedServer{one}
	}
	return list, nil
}

// loadSavedServer returns the HTTPS address and pin to use instead of the configured from, if the
// agent moved there before.
func loadSavedServer(from string) (url, pin string) {
	if stateDir() == "" {
		return from, ""
	}
	list, err := savedServers()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("saved server address: %v", err)
	}
	for _, s := range list {
		if s.From == from && s.Pin != "" {
			return s.URL, s.Pin
		}
	}
	return from, ""
}

// moveToHTTPS is the agent's answer to a pin from a server it reaches over plain HTTP: if the same
// address answers over HTTPS with that key, it remembers the move and restarts on HTTPS.
func (a *agent) moveToHTTPS(pin string) {
	t := a.target()
	if !strings.HasPrefix(t.url, "http://") || !a.moving.CompareAndSwap(false, true) {
		return
	}
	defer a.moving.Store(false)
	if stateDir() == "" {
		log.Print("the server offers HTTPS, but without a state directory the agent can't remember the move; staying on HTTP")
		return
	}
	url := "https://" + strings.TrimPrefix(t.url, "http://")
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: pinnedTLS(pin)}}
	resp, err := client.Get(url + "/api/me")
	if err != nil {
		log.Printf("the server offers HTTPS, but %s doesn't answer with its key: %v; staying on HTTP", url, err)
		return
	}
	resp.Body.Close()
	list, _ := savedServers()
	list = slices.DeleteFunc(list, func(s savedServer) bool { return s.From == t.from })
	b, _ := json.Marshal(append(list, savedServer{From: t.from, URL: url, Pin: pin}))
	if err := writeAtomic(filepath.Join(stateDir(), "server.json"), b); err != nil {
		log.Printf("can't remember the move to HTTPS: %v", err)
		return
	}
	log.Printf("moving to %s", url)
	if a.restart != nil {
		a.restart()
	}
}
