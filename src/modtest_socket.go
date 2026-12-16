package unidash

// A stand-in for a local API on a unix socket, like Docker's, for module test: test.json's "socket" (and a case's)
// maps "METHOD /path" to the JSON it answers, and {socket} in its settings is the socket's path.

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// startFakeSocket serves answers on a unix socket in dir. A key is "METHOD /path", a * standing for one part of the
// path, the query left out; its value is the JSON answered with 200, or null for 204. Anything else is 404.
func startFakeSocket(dir string, answers map[string]json.RawMessage) (path string, stop func(), err error) {
	type route struct {
		method string
		parts  []string
		body   json.RawMessage
	}
	var routes []route
	for k, v := range answers {
		method, p, ok := strings.Cut(k, " ")
		if !ok || !strings.HasPrefix(p, "/") {
			return "", nil, fmt.Errorf("socket: %q isn't like \"GET /containers/json\"", k)
		}
		if !json.Valid(v) {
			return "", nil, fmt.Errorf("socket: %q's answer isn't JSON", k)
		}
		routes = append(routes, route{method, strings.Split(p, "/"), v})
	}
	path = filepath.Join(dir, "api.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		parts := strings.Split(r.URL.Path, "/")
	next:
		for _, rt := range routes {
			if rt.method != r.Method || len(rt.parts) != len(parts) {
				continue
			}
			for i, p := range rt.parts {
				if p != "*" && p != parts[i] {
					continue next
				}
			}
			if string(rt.body) == "null" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write(append(rt.body, '\n'))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, `{"message":"test.json's socket has no answer to %s %s"}`+"\n", r.Method, r.URL.Path)
	})}
	go srv.Serve(l)
	return path, func() { srv.Close() }, nil
}

// withSocket puts a fake socket's path in for {socket} in settings.
func withSocket(set map[string]string, path string) {
	for k, v := range set {
		set[k] = strings.ReplaceAll(v, "{socket}", path)
	}
}

// fileSocket is test.json's own "socket", for the run before its cases and those without one of their own.
func (t *tester) fileSocket() map[string]json.RawMessage {
	var tf struct {
		Socket map[string]json.RawMessage `json:"socket"`
	}
	if b, err := os.ReadFile(filepath.Join(t.m.Dir, "test.json")); err == nil {
		json.Unmarshal(b, &tf)
	}
	return tf.Socket
}

// socket is a case's stand-in API: its own, else test.json's.
func (c *testCase) socket(t *tester) map[string]json.RawMessage {
	if c.Socket != nil {
		return c.Socket
	}
	return t.fileSocket()
}

// namesTable says if a message names one of the module's tables from arrays in its "table" key: a log module's
// message that fills them rather than being a line.
func namesTable(m *Module, msg []byte) bool {
	var v struct {
		Table string `json:"table"`
	}
	json.Unmarshal(msg, &v)
	t, ok := m.Tables[v.Table]
	return ok && t.From != ""
}
