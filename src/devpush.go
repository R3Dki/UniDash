package unidash

// Pushes from devices that can't run an agent (docs/modules.md, "Pushes from devices"): inverters, smart plugs,
// sensors, scripts on routers send to POST or GET /api/push/<source> on UniDash's own port, with that server source's
// push key. Its module declares "push" in module.json: "message" makes each push a message of the source as it is,
// "stdin" hands it to the run script as one JSON line on its standard input, to convert a vendor's format.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func (s *Server) devicePushRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/push/{source}", s.devicePush)
	mux.HandleFunc("GET /api/push/{source}", s.devicePush)
	mux.HandleFunc("POST /api/instances/{name}/push-key", s.admin(s.own(sourceOrg, s.makePushKey)))
	mux.HandleFunc("DELETE /api/instances/{name}/push-key", s.admin(s.own(sourceOrg, s.deletePushKey)))
}

// pushKeyOf returns the push key a request carries: a bearer token, the password of basic auth (any user name), or
// ?key= for devices that can only call a URL.
func pushKeyOf(r *http.Request) string {
	if t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return t
	}
	if _, p, ok := r.BasicAuth(); ok {
		return p
	}
	return r.URL.Query().Get("key")
}

type pushChecked struct{} // on a push whose key was checked and body read here, for roles.go's forward

func (s *Server) devicePush(w http.ResponseWriter, r *http.Request) {
	name, from := r.PathValue("source"), s.clientAddr(r)
	tries := []tryKey{{"push " + from, 15 * time.Minute}} // auth.go's throttle: wrong keys cost time
	if wait := s.logins.try(time.Now(), tries); wait > 0 {
		tooMany(w, wait)
		return
	}
	var in *Instance
	s.st.view(func(st *State) { in = st.Instances[name] })
	if key := pushKeyOf(r); key == "" || in == nil || in.PushKey == "" ||
		subtle.ConstantTimeCompare([]byte(in.PushKey), []byte(hashToken(key))) != 1 {
		w.Header().Set("WWW-Authenticate", `Basic realm="unidash"`)
		http.Error(w, "send the source's push key", http.StatusUnauthorized)
		return
	}
	s.logins.right(tries)
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(s.rule().MaxMessage)))
	if err != nil {
		status := http.StatusBadRequest
		if errors.As(err, new(*http.MaxBytesError)) {
			status = http.StatusRequestEntityTooLarge
		}
		http.Error(w, err.Error(), status)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body)) // for the instance running the source, if that's another
	if s.elsewhere(w, r.WithContext(context.WithValue(r.Context(), pushChecked{}, true)), "server/"+name) {
		return
	}
	m := s.mod(in.Module)
	if m == nil || m.Push == "" {
		http.Error(w, "source "+name+"'s module doesn't take pushes", http.StatusNotFound)
		return
	}
	why := m.Blocked
	if why == "" {
		s.st.view(func(st *State) { why = sourceOff(st, in) }) // orgs.go
	}
	if why == "" && !s.runsHere(name) {
		why = "it isn't running on any instance now"
	}
	if why != "" {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "source "+name+" doesn't run: "+why, http.StatusServiceUnavailable)
		return
	}
	org := orgID(in.Org)
	if err := s.pushRate(name, org); err != nil {
		w.Header().Set("Retry-After", "1")
		http.Error(w, err.Error(), http.StatusTooManyRequests)
		return
	}
	if m.Push == "stdin" {
		s.mu.Lock()
		sr := s.runners[name]
		s.mu.Unlock()
		line, _ := json.Marshal(stdinLine(r, body, from, time.Now()))
		if sr == nil || sr.in == nil || !sr.push(append(line, '\n')) {
			w.Header().Set("Retry-After", "5")
			http.Error(w, "source "+name+"'s run script isn't taking pushes as fast as they come: try again", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	msg, err := pushMessage(r, body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if len(msg) > s.rule().MaxMessage {
		http.Error(w, "the message is over the largest allowed", http.StatusRequestEntityTooLarge)
		return
	}
	seq := s.hub.publish(s.hub.ensureIn(org, "server/"+name, m.ID, false), msg)
	if ls := s.hub.logs.Load(); ls != nil { // a log module's lines: answered once they're safe, as other pushes are
		if err := ls.waitSaved(r.Context(), seq); err != nil {
			http.Error(w, "the lines weren't saved: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// pushRate counts a push against its source's pushes a second (Rules), and says whether the organization's log lines
// or bytes a second are used up: those a log module's lines are held to (quota.go's intake), refused here instead.
func (s *Server) pushRate(name string, org int) error {
	lim, o := s.orgLimits()[org], " org "+strconv.Itoa(org)
	rate, lines, bytes := s.rule().SourcePushRate, s.share("lines"+o, lim.LinesPerSec), s.share("bytes"+o, lim.BytesPerSec)
	q := &s.quota
	q.mu.Lock()
	defer q.mu.Unlock()
	if g, _ := q.gate("lines" + o); !g.take(0, lines) {
		return overLimit("the organization's", "lines a second", lim.LinesPerSec)
	}
	if g, _ := q.gate("bytes" + o); !g.take(0, bytes) {
		return overLimit("the organization's", "bytes a second", lim.BytesPerSec)
	}
	if g, _ := q.gate("pushes source " + name); !g.take(1, rate) {
		return quotaError("too many pushes to source " + name + ": it takes " + strconv.FormatInt(rate, 10) + " a second")
	}
	return nil
}

// pushMessage is a push as the source's message: a JSON body as it is (on one line), whatever its content type says
// (curl -d sends JSON as a form); or else the fields of a form or of the URL, but key, as a JSON object, numbers as
// numbers.
func pushMessage(r *http.Request, body []byte) ([]byte, error) {
	var b bytes.Buffer
	if json.Compact(&b, body) == nil {
		return b.Bytes(), nil
	}
	fields := r.URL.Query()
	if len(bytes.TrimSpace(body)) > 0 {
		if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/x-www-form-urlencoded") {
			return nil, errors.New("send JSON, a form or fields in the URL")
		}
		var err error
		if fields, err = url.ParseQuery(string(body)); err != nil {
			return nil, errors.New("bad form: " + err.Error())
		}
	}
	out := map[string]any{}
	for k, vs := range fields {
		if k != "key" && len(vs) > 0 {
			out[k] = fieldValue(vs[0])
		}
	}
	return json.Marshal(out)
}

// fieldValue is a form's or URL's field as JSON: a number if it is one as JSON writes them (21.5, -3, 1e6; not 007
// or 1.), else the text.
func fieldValue(v string) any {
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	if v != "" && (v[0] == '-' || digit(v[0])) && digit(v[len(v)-1]) && json.Valid([]byte(v)) {
		return json.Number(v)
	}
	return v
}

// pushIn is a push as a run script reads it on its standard input, one JSON line each.
type pushIn struct {
	Method  string            `json:"method"`
	Query   map[string]string `json:"query"` // the URL's fields, but key
	Type    string            `json:"type,omitempty"`
	Headers map[string]string `json:"headers,omitempty"` // the request's, but credentials and UniDash's own
	Body    json.RawMessage   `json:"body,omitempty"`    // a JSON body as JSON, text as a string
	Base64  []byte            `json:"base64,omitempty"`  // any other body
	From    string            `json:"from"`              // the sender's address
	Time    int64             `json:"time"`              // unix milliseconds
}

func stdinLine(r *http.Request, body []byte, from string, now time.Time) pushIn {
	p := pushIn{Method: r.Method, Query: map[string]string{}, Type: r.Header.Get("Content-Type"), Headers: pushHeaders(r.Header),
		From: from, Time: now.UnixMilli()}
	for k, vs := range r.URL.Query() {
		if k != "key" && len(vs) > 0 {
			p.Query[k] = vs[0]
		}
	}
	switch {
	case len(body) == 0:
	case json.Valid(body):
		p.Body = body // Marshal writes it compact, on one line
	case utf8.Valid(body):
		p.Body, _ = json.Marshal(string(body))
	default:
		p.Base64 = body
	}
	return p
}

// pushHeaders are a push's headers for its run script, a vendor's signature or device id say: the first value of
// each, without the key (Authorization), cookies, or what instances of a cluster add when they pass it on.
func pushHeaders(h http.Header) map[string]string {
	m := map[string]string{}
	for k, vs := range h {
		switch {
		case len(vs) == 0, k == "Authorization", k == "Proxy-Authorization", k == "Cookie", k == "Content-Type",
			strings.HasPrefix(k, "X-Unidash-"):
		default:
			m[k] = vs[0]
		}
	}
	return m
}

// makePushKey gives a source a new push key, shown once; the old one stops working at once.
func (s *Server) makePushKey(w http.ResponseWriter, r *http.Request) {
	key := "udk_" + rand.Text()
	if err := s.setPushKey(r.PathValue("name"), hashToken(key)); err != nil {
		httpError(w, err)
		return
	}
	writeJSON(w, map[string]string{"key": key})
}

func (s *Server) deletePushKey(w http.ResponseWriter, r *http.Request) {
	if err := s.setPushKey(r.PathValue("name"), ""); err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// setPushKey keeps a source's push key's hash, or none. Provisioned sources take one too: keys are never in files.
func (s *Server) setPushKey(name, hash string) error {
	return s.st.update(func(st *State) error {
		in := st.Instances[name]
		if in == nil {
			return errNotFound
		}
		if m := s.mod(in.Module); hash != "" && (m == nil || m.Push == "") {
			return errors.New("its module doesn't take pushes")
		}
		c := *in
		c.PushKey = hash
		st.Instances[name] = &c
		return nil
	})
}
