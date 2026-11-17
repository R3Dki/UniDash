package main

// docker.go: running containers with the docker command, and their CPU and memory from the Docker API.

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"
)

func docker(args ...string) (string, error) {
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("docker %s: %v: %s", strings.Join(args[:min(3, len(args))], " "), err, out)
	}
	return string(out), nil
}

// dockerAPI talks to the daemon the docker command uses (Docker Desktop's socket, say).
func dockerAPI() *http.Client {
	host, _ := docker("context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
	sock := strings.TrimPrefix(strings.TrimSpace(host), "unix://")
	if sock == "" {
		sock = "/var/run/docker.sock"
	}
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
}

type sample struct {
	t         time.Time
	cpu       uint64 // ns of CPU used since the container started
	mem, anon uint64 // bytes: as docker stats shows (usage less inactive file cache), and anonymous memory (≈ RSS)
}

func statsOnce(c *http.Client, name string) (sample, error) {
	resp, err := c.Get("http://docker/containers/" + name + "/stats?stream=false&one-shot=true")
	if err != nil {
		return sample{}, err
	}
	defer resp.Body.Close()
	var s struct {
		CPU struct {
			Usage struct {
				Total uint64 `json:"total_usage"`
			} `json:"cpu_usage"`
		} `json:"cpu_stats"`
		Mem struct {
			Usage uint64            `json:"usage"`
			Stats map[string]uint64 `json:"stats"`
		} `json:"memory_stats"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		return sample{}, err
	}
	return sample{time.Now(), s.CPU.Usage.Total, s.Mem.Usage - s.Mem.Stats["inactive_file"], s.Mem.Stats["anon"]}, nil
}

// A sampler takes a container's stats every second.
type sampler struct {
	mu      sync.Mutex
	samples []sample
}

func watch(ctx context.Context, c *http.Client, name string) *sampler {
	s := &sampler{}
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			if x, err := statsOnce(c, name); err == nil && x.cpu > 0 {
				s.mu.Lock()
				s.samples = append(s.samples, x)
				if len(s.samples) > 100_000 {
					s.samples = s.samples[50_000:]
				}
				s.mu.Unlock()
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return s
}

// Usage is a container's CPU and memory over a while.
type Usage struct {
	Cores                float64 // CPU used, in cores
	MemAvgMB, MemMaxMB   float64 // as docker stats shows it
	AnonAvgMB, AnonMaxMB float64
}

func (s *sampler) window(from, to time.Time) Usage {
	s.mu.Lock()
	defer s.mu.Unlock()
	var in []sample
	for _, x := range s.samples {
		if !x.t.Before(from) && !x.t.After(to) {
			in = append(in, x)
		}
	}
	var u Usage
	if len(in) < 2 {
		return u
	}
	a, b := in[0], in[len(in)-1]
	if b.cpu >= a.cpu { // a restart in between starts the counter again
		u.Cores = float64(b.cpu-a.cpu) / float64(b.t.Sub(a.t).Nanoseconds())
	}
	for _, x := range in {
		u.MemAvgMB += float64(x.mem) / 1e6 / float64(len(in))
		u.AnonAvgMB += float64(x.anon) / 1e6 / float64(len(in))
		u.MemMaxMB = max(u.MemMaxMB, float64(x.mem)/1e6)
		u.AnonMaxMB = max(u.AnonMaxMB, float64(x.anon)/1e6)
	}
	return u
}

// cores is the CPU used over the last d.
func (s *sampler) cores(d time.Duration) float64 {
	now := time.Now()
	return s.window(now.Add(-d), now).Cores
}
