package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// Logs pushed to UniDash's own port: Loki's push API (POST /loki/api/v1/push) and OpenTelemetry
// logs over HTTP (POST /v1/logs), with an API token whose user may see the push module. They go
// to the built-in log feed server/push, so Promtail, Alloy or an OpenTelemetry exporter can point
// straight at UniDash. (The loki and otlp modules do the same on a port of their own, with a key.)

const pushModule = "push"

var pushManifest = Manifest{Name: "Pushed logs", Description: "Logs pushed to UniDash's own port with the Loki or OpenTelemetry API.",
	Keep: 500, Size: [2]int{6, 4}, Capabilities: []string{"read"},
	Logs: &LogSpec{Labels: map[string]string{"service_name": "", "job": "", "host": "", "container": "", "app": "", "namespace": ""}}}

func init() {
	if err := pushManifest.check(pushModule); err != nil {
		panic(err)
	}
}

// pushHandler takes one kind of push ("loki" or "otlp").
func (s *Server) pushHandler(kind string) http.HandlerFunc {
	c := rcvConfig{kind: kind, labels: map[string]bool{}}
	for _, l := range strings.Split(rcvDefaults[kind][1], ",") {
		c.labels[l] = true
	}
	sem := make(chan struct{}, rcvDecoding)
	return func(w http.ResponseWriter, r *http.Request) {
		name, u := s.who(r)
		if u == nil || !u.canSee(pushModule) {
			w.Header().Set("WWW-Authenticate", `Basic realm="unidash"`)
			http.Error(w, "send an API token (full access) of a user who may see pushed logs", http.StatusUnauthorized)
			return
		}
		sem <- struct{}{}
		defer func() { <-sem }()
		body, status, err := rcvBody(w, r)
		proto := strings.Contains(r.Header.Get("Content-Type"), "protobuf")
		var es []rcvEntry
		if err == nil {
			decode := c.loki
			if kind == "otlp" {
				decode = c.otlp
			}
			if es, err = decode(body, proto); err != nil {
				status = http.StatusBadRequest
			}
		}
		if err != nil {
			http.Error(w, err.Error(), status)
			return
		}
		size := 0
		for _, e := range es {
			size += len(e.Line)
		}
		if err := s.pushQuota(u.inOrg(), name, u, len(es), size); err != nil { // quota.go
			http.Error(w, err.Error(), http.StatusTooManyRequests)
			return
		}
		f := s.hub.ensureIn(u.inOrg(), "server/"+pushModule, pushModule, false) // its organization's own (orgs.go)
		f.setKeep(pushManifest.Keep)
		for start := 0; start < len(es); { // messages under the size limit, as the receivers print them
			n, size := 0, 0
			for start+n < len(es) && (n == 0 || size < rcvBatch) {
				c.keep(&es[start+n])
				b, _ := json.Marshal(es[start+n])
				size += len(b)
				n++
			}
			msg, _ := json.Marshal(map[string]any{"lines": es[start : start+n]})
			s.hub.publish(f, msg)
			start += n
		}
		if kind == "loki" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if proto {
			w.Header().Set("Content-Type", "application/x-protobuf")
			return
		}
		io.WriteString(w, "{}")
	}
}
