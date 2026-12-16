// "unidash kubernetes" is the kubernetes module's engine: it talks to a cluster's API server over HTTPS, with the
// standard library only (no client-go), as a kubeconfig or a pod's service account says:
//
//   - "watch" reads the cluster every -every into the module's records and history tables, polls its events as log
//     lines (stream "events"), and follows the pods' logs when asked (kube_watch.go).
//   - every other subcommand is one of the module's actions, with its arguments as ARG_<KEY> (kube_actions.go).
//
// This file is the client: kubeconfigs (their YAML), credentials (certificates, tokens, exec plugins, a pod's service
// account), requests, and exec over a websocket.
package unidash

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// kubeClient talks to one cluster's API server.
type kubeClient struct {
	base     string                                      // https://host:6443, http://kube for a unix socket
	hc       *http.Client                                // requests; no timeout, as log streams last
	tls      *tls.Config                                 // nil for http:// and unix://
	dial     func(ctx context.Context) (net.Conn, error) // to the server, for exec's websocket
	auth     func(r *http.Request) error                 // puts the credentials on a request; nil for none
	forget   func()                                      // drops a cached exec-plugin credential, after a 401
	context  string                                      // the kubeconfig's context in use
	contexts []string                                    // all its contexts
	source   string                                      // where the settings came from: a file, "in-cluster" or the URL
}

// kubeError is the API server's answer of 400 or more, with its message.
type kubeError struct {
	code int
	msg  string
}

func (e *kubeError) Error() string { return e.msg }

// kubeCode is an error's HTTP status from the API server, or 0.
func kubeCode(err error) int {
	var ke *kubeError
	if errors.As(err, &ke) {
		return ke.code
	}
	return 0
}

const kubeSA = "/var/run/secrets/kubernetes.io/serviceaccount" // a pod's service account

// newKubeClient connects as where says: a kubeconfig file's path ("" finds one: $KUBECONFIG, ~/.kube/config, else a
// pod's service account), "in-cluster", or the server's own address (http(s)://, like kubectl proxy's, or
// unix://path) with no credentials. context picks one of a kubeconfig's contexts; "" is its current one.
func newKubeClient(where, context string) (*kubeClient, error) {
	where = strings.TrimSpace(where)
	if strings.HasPrefix(where, "http://") || strings.HasPrefix(where, "https://") || strings.HasPrefix(where, "unix://") {
		return kubeConnect(where, nil, nil, where)
	}
	if where == "in-cluster" || where == "" && os.Getenv("KUBECONFIG") == "" && os.Getenv("KUBERNETES_SERVICE_HOST") != "" && !kubeHomeConfig() {
		return kubeInCluster()
	}
	path := where
	if path == "" {
		for _, p := range filepath.SplitList(os.Getenv("KUBECONFIG")) { // shortcut: kubectl merges them all; this takes the first there is
			if _, err := os.Stat(p); err == nil {
				path = p
				break
			}
		}
	}
	if path == "" {
		home, _ := os.UserHomeDir()
		path = filepath.Join(home, ".kube", "config")
		if !kubeHomeConfig() {
			return nil, fmt.Errorf("no kubeconfig: there's no %s for the user UniDash runs as, $KUBECONFIG isn't set, and it isn't running in a pod; give the kubeconfig's path in the module's settings (see its README)", path)
		}
	} else if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, _ := os.UserHomeDir()
		path = filepath.Join(home, rest)
	}
	if outboundRestricted {
		return nil, errors.New("a kubeconfig is a file on the server, internal to it: an organization's sources may not read one, unless a server admin allows internal addresses for the source")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("can't read the kubeconfig %s: %v (UniDash reads it as the user it runs as)", path, errors.Unwrap(err))
	}
	k, err := kubeFromConfig(b, filepath.Dir(path), context)
	if err != nil {
		return nil, fmt.Errorf("kubeconfig %s: %w", path, err)
	}
	k.source = path
	return k, nil
}

func kubeHomeConfig() bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(home, ".kube", "config"))
	return err == nil
}

// kubeInCluster uses the service account of the pod it runs in.
func kubeInCluster() (*kubeClient, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, errors.New("not running in a pod: KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT aren't set")
	}
	if outboundRestricted {
		return nil, errors.New("a pod's service account is internal to the server: an organization's sources may not use it")
	}
	ca, err := os.ReadFile(kubeSA + "/ca.crt")
	if err != nil {
		return nil, fmt.Errorf("the pod's service account: %w", err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	k, err := kubeConnect("https://"+net.JoinHostPort(host, port), &tls.Config{RootCAs: pool}, kubeTokenFile(kubeSA+"/token"), "in-cluster")
	if err == nil {
		k.context = "in-cluster"
	}
	return k, err
}

// kubeTokenFile reads a token from a file for each request: a pod's service-account token is replaced as it ages.
func kubeTokenFile(path string) func(*http.Request) error {
	return func(r *http.Request) error {
		b, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("token file: %w", err)
		}
		r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(b)))
		return nil
	}
}

// kubeConnect makes a client for a server address; tc nil is the system's certificate authorities.
func kubeConnect(server string, tc *tls.Config, auth func(*http.Request) error, source string) (*kubeClient, error) {
	u, err := url.Parse(strings.TrimRight(server, "/"))
	if err != nil || u.Host == "" && u.Scheme != "unix" {
		return nil, fmt.Errorf("the server's address %q isn't a URL like https://host:6443", server)
	}
	k := &kubeClient{base: strings.TrimRight(server, "/"), auth: auth, source: source}
	var dial func(ctx context.Context, network, addr string) (net.Conn, error)
	switch u.Scheme {
	case "unix":
		if outboundRestricted {
			return nil, errors.New("a unix socket is internal to the server: an organization's sources may not use one")
		}
		k.base = "http://kube"
		dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", u.Path)
		}
	case "http", "https":
		dial = outboundDialer().DialContext
		if u.Scheme == "https" {
			if tc == nil {
				tc = &tls.Config{}
			}
			k.tls = tc
		}
	default:
		return nil, fmt.Errorf("the server's address %q isn't https://, http:// or unix://", server)
	}
	hostport := u.Host
	if u.Port() == "" && u.Scheme != "unix" {
		hostport = net.JoinHostPort(u.Hostname(), map[string]string{"http": "80", "https": "443"}[u.Scheme])
	}
	k.dial = func(ctx context.Context) (net.Conn, error) { return dial(ctx, "tcp", hostport) }
	k.hc = &http.Client{Transport: &http.Transport{DialContext: dial, TLSClientConfig: tc, ForceAttemptHTTP2: true,
		TLSHandshakeTimeout: 15 * time.Second, IdleConnTimeout: 90 * time.Second, MaxIdleConnsPerHost: 8}}
	return k, nil
}

// ---- kubeconfig

type kubeConfig struct {
	CurrentContext string `json:"current-context"`
	Clusters       []struct {
		Name    string
		Cluster struct {
			Server     string
			CAData     string `json:"certificate-authority-data"`
			CA         string `json:"certificate-authority"`
			Insecure   bool   `json:"insecure-skip-tls-verify"`
			ServerName string `json:"tls-server-name"`
		}
	}
	Users []struct {
		Name string
		User struct {
			CertData     string `json:"client-certificate-data"`
			Cert         string `json:"client-certificate"`
			KeyData      string `json:"client-key-data"`
			Key          string `json:"client-key"`
			Token        string
			TokenFile    string `json:"tokenFile"`
			Username     string
			Password     string
			Exec         *kubeExecPlugin
			AuthProvider any `json:"auth-provider"`
		}
	}
	Contexts []struct {
		Name    string
		Context struct{ Cluster, User string }
	}
}

type kubeExecPlugin struct {
	Command    string
	Args       []string
	Env        []struct{ Name, Value string }
	APIVersion string `json:"apiVersion"`
}

// kubeFromConfig makes a client from a kubeconfig's context; dir is the file's folder, which its relative paths are in.
func kubeFromConfig(b []byte, dir, context string) (*kubeClient, error) {
	v, err := kubeYAML(b)
	if err != nil {
		return nil, err
	}
	j, _ := json.Marshal(v)
	var cfg kubeConfig
	if err := json.Unmarshal(j, &cfg); err != nil {
		return nil, fmt.Errorf("not a kubeconfig: %v", err)
	}
	var names []string
	for _, c := range cfg.Contexts {
		names = append(names, c.Name)
	}
	name := cmp.Or(strings.TrimSpace(context), cfg.CurrentContext)
	if name == "" {
		return nil, fmt.Errorf("it has no current-context: pick one of its contexts (%s) in the module's settings", strings.Join(names, ", "))
	}
	i := slicesIndexFunc(len(cfg.Contexts), func(i int) bool { return cfg.Contexts[i].Name == name })
	if i < 0 {
		return nil, fmt.Errorf("it has no context %q; it has %s", name, cmp.Or(strings.Join(names, ", "), "none"))
	}
	cx := cfg.Contexts[i].Context
	ci := slicesIndexFunc(len(cfg.Clusters), func(i int) bool { return cfg.Clusters[i].Name == cx.Cluster })
	if ci < 0 {
		return nil, fmt.Errorf("context %s's cluster %q isn't in it", name, cx.Cluster)
	}
	cl := cfg.Clusters[ci].Cluster
	file := func(p string) string {
		if p != "" && !filepath.IsAbs(p) {
			return filepath.Join(dir, p)
		}
		return p
	}
	// data (base64) or a file: what it holds
	read := func(what, data, path string) ([]byte, error) {
		if data != "" {
			b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(data))
			if err != nil {
				return nil, fmt.Errorf("%s-data isn't base64", what)
			}
			return b, nil
		}
		if path == "" {
			return nil, nil
		}
		b, err := os.ReadFile(file(path))
		if err != nil {
			return nil, fmt.Errorf("%s: %v", what, err)
		}
		return b, nil
	}
	tc := &tls.Config{ServerName: cl.ServerName, InsecureSkipVerify: cl.Insecure}
	ca, err := read("certificate-authority", cl.CAData, cl.CA)
	if err != nil {
		return nil, err
	}
	if ca != nil {
		tc.RootCAs = x509.NewCertPool()
		if !tc.RootCAs.AppendCertsFromPEM(ca) {
			return nil, errors.New("its certificate-authority has no PEM certificate")
		}
	}
	var auth func(*http.Request) error
	var forget func()
	if cx.User != "" {
		ui := slicesIndexFunc(len(cfg.Users), func(i int) bool { return cfg.Users[i].Name == cx.User })
		if ui < 0 {
			return nil, fmt.Errorf("context %s's user %q isn't in it", name, cx.User)
		}
		u := cfg.Users[ui].User
		cert, err := read("client-certificate", u.CertData, u.Cert)
		if err != nil {
			return nil, err
		}
		key, err := read("client-key", u.KeyData, u.Key)
		if err != nil {
			return nil, err
		}
		if cert != nil || key != nil {
			pair, err := tls.X509KeyPair(cert, key)
			if err != nil {
				return nil, fmt.Errorf("its client certificate: %v", err)
			}
			tc.Certificates = []tls.Certificate{pair}
		}
		switch {
		case u.Token != "":
			auth = func(r *http.Request) error { r.Header.Set("Authorization", "Bearer "+u.Token); return nil }
		case u.TokenFile != "":
			auth = kubeTokenFile(file(u.TokenFile))
		case u.Username != "":
			auth = func(r *http.Request) error { r.SetBasicAuth(u.Username, u.Password); return nil }
		case u.Exec != nil:
			if outboundRestricted {
				return nil, errors.New("its user logs in with a command (exec), which an organization's sources may not run")
			}
			p := u.Exec
			if strings.ContainsRune(p.Command, filepath.Separator) {
				p.Command = file(p.Command) // as kubectl does: a path, relative to the kubeconfig
			}
			c := &kubeExecCred{plugin: p, server: cl.Server}
			auth, forget = c.auth, c.forget
			tc.GetClientCertificate = c.cert
		case u.AuthProvider != nil:
			return nil, errors.New("its user logs in with an auth-provider (the old gcp, azure and oidc logins), which UniDash doesn't support: use a token, a client certificate or an exec plugin (see the module's README)")
		}
	}
	k, err := kubeConnect(cl.Server, tc, auth, "")
	if err != nil {
		return nil, err
	}
	k.forget, k.context, k.contexts = forget, name, names
	return k, nil
}

func slicesIndexFunc(n int, f func(int) bool) int {
	for i := range n {
		if f(i) {
			return i
		}
	}
	return -1
}

// kubeExecCred runs a kubeconfig's exec plugin (aws eks get-token, gke-gcloud-auth-plugin, kubelogin…) for a
// credential, and keeps it until it expires.
type kubeExecCred struct {
	plugin *kubeExecPlugin
	server string
	mu     sync.Mutex
	token  string
	pair   *tls.Certificate
	until  time.Time
}

func (c *kubeExecCred) get() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.until) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.plugin.Command, c.plugin.Args...)
	info, _ := json.Marshal(map[string]any{"apiVersion": cmp.Or(c.plugin.APIVersion, "client.authentication.k8s.io/v1"), "kind": "ExecCredential",
		"spec": map[string]any{"interactive": false, "cluster": map[string]any{"server": c.server}}})
	cmd.Env = append(os.Environ(), "KUBERNETES_EXEC_INFO="+string(info))
	for _, e := range c.plugin.Env {
		cmd.Env = append(cmd.Env, e.Name+"="+e.Value)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("the kubeconfig's login command %s: %v %s", c.plugin.Command, err, clip(strings.TrimSpace(stderr.String()), 500))
	}
	var cred struct {
		Status struct {
			Token                 string
			ClientCertificateData string     `json:"clientCertificateData"`
			ClientKeyData         string     `json:"clientKeyData"`
			Expiration            *time.Time `json:"expirationTimestamp"`
		}
	}
	if err := json.Unmarshal(out, &cred); err != nil {
		return fmt.Errorf("the kubeconfig's login command %s didn't print an ExecCredential: %v", c.plugin.Command, err)
	}
	c.token, c.pair = cred.Status.Token, nil
	if cred.Status.ClientCertificateData != "" {
		pair, err := tls.X509KeyPair([]byte(cred.Status.ClientCertificateData), []byte(cred.Status.ClientKeyData))
		if err != nil {
			return fmt.Errorf("the kubeconfig's login command's certificate: %v", err)
		}
		c.pair = &pair
	}
	c.until = time.Now().Add(10 * time.Minute) // without an expiry: asked again now and then
	if e := cred.Status.Expiration; e != nil {
		c.until = e.Add(-30 * time.Second)
	}
	return nil
}

func (c *kubeExecCred) auth(r *http.Request) error {
	if err := c.get(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" {
		r.Header.Set("Authorization", "Bearer "+c.token)
	}
	return nil
}

func (c *kubeExecCred) cert(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
	if err := c.get(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pair != nil {
		return c.pair, nil
	}
	return &tls.Certificate{}, nil
}

func (c *kubeExecCred) forget() {
	c.mu.Lock()
	c.until = time.Time{}
	c.mu.Unlock()
}

// kubeYAML reads the YAML kubeconfigs are written in, by kubectl, kind, k3s, minikube and the clouds: block maps and
// lists, plain and quoted scalars, comments, and flow values that are JSON ([], {}, ["a", "b"]). JSON is read as JSON.
// shortcut: no anchors, tags, block scalars (|, >) or plain scalars over several lines; a YAML library if a real
// kubeconfig turns out to need them.
func kubeYAML(b []byte) (any, error) {
	if t := bytes.TrimSpace(b); len(t) > 0 && t[0] == '{' {
		var v any
		return v, json.Unmarshal(t, &v)
	}
	type line struct {
		ind  int
		text string
		n    int
	}
	var ls []line
	for i, raw := range strings.Split(string(b), "\n") {
		s := strings.TrimRight(raw, " \t\r")
		t := strings.TrimLeft(s, " ")
		if t == "" || t[0] == '#' || t == "---" {
			continue
		}
		if t[0] == '\t' {
			return nil, fmt.Errorf("line %d: indented with a tab", i+1)
		}
		ls = append(ls, line{len(s) - len(t), t, i + 1})
	}
	if len(ls) == 0 {
		return map[string]any{}, nil
	}
	dash := func(t string) bool { return t == "-" || strings.HasPrefix(t, "- ") }
	p := 0
	var node func(ind int) (any, error)
	node = func(ind int) (any, error) {
		if dash(ls[p].text) {
			list := []any{}
			for p < len(ls) && ls[p].ind == ind && dash(ls[p].text) {
				rest := strings.TrimLeft(ls[p].text[1:], " ")
				if rest == "" {
					p++
					var v any
					if p < len(ls) && ls[p].ind > ind {
						var err error
						if v, err = node(ls[p].ind); err != nil {
							return nil, err
						}
					}
					list = append(list, v)
					continue
				}
				ls[p] = line{ind + len(ls[p].text) - len(rest), rest, ls[p].n} // the item starts a node at its own column
				v, err := node(ls[p].ind)
				if err != nil {
					return nil, err
				}
				list = append(list, v)
			}
			return list, nil
		}
		m := map[string]any{}
		for p < len(ls) && ls[p].ind == ind && !dash(ls[p].text) {
			l := ls[p]
			k, v, ok := kubeYAMLKey(l.text)
			if !ok {
				if len(m) == 0 { // a lone value, as a list's item
					p++
					return kubeYAMLScalar(l.text), nil
				}
				return nil, fmt.Errorf("line %d: not a key: value", l.n)
			}
			p++
			if v != "" {
				m[k] = kubeYAMLScalar(v)
				continue
			}
			m[k] = nil
			if p < len(ls) && (ls[p].ind > ind || ls[p].ind == ind && dash(ls[p].text)) {
				c, err := node(ls[p].ind)
				if err != nil {
					return nil, err
				}
				m[k] = c
			}
		}
		return m, nil
	}
	v, err := node(ls[0].ind)
	if err == nil && p < len(ls) {
		err = fmt.Errorf("line %d: indented where it can't be", ls[p].n)
	}
	return v, err
}

// kubeYAMLKey splits "key: value" (or "key:"); ok is false for a line that isn't one.
func kubeYAMLKey(t string) (key, value string, ok bool) {
	if t[0] == '"' || t[0] == '\'' {
		end := strings.IndexByte(t[1:], t[0])
		if end < 0 {
			return "", "", false
		}
		rest := t[end+2:]
		if rest != ":" && !strings.HasPrefix(rest, ": ") {
			return "", "", false
		}
		return t[1 : end+1], strings.TrimSpace(strings.TrimPrefix(rest, ":")), true
	}
	if i := strings.Index(t, ": "); i > 0 {
		return t[:i], strings.TrimSpace(t[i+2:]), true
	}
	if strings.HasSuffix(t, ":") && len(t) > 1 {
		return t[:len(t)-1], "", true
	}
	return "", "", false
}

func kubeYAMLScalar(s string) any {
	switch {
	case s[0] == '"':
		if end := strings.LastIndexByte(s, '"'); end > 0 {
			if u, err := strconv.Unquote(s[:end+1]); err == nil {
				return u
			}
			return s[1:end]
		}
	case s[0] == '\'':
		if end := strings.LastIndexByte(s, '\''); end > 0 {
			return strings.ReplaceAll(s[1:end], "''", "'")
		}
	case s[0] == '[' || s[0] == '{':
		var v any
		if json.Unmarshal([]byte(s), &v) == nil {
			return v
		}
	}
	if i := strings.Index(s, " #"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	switch s {
	case "true", "True", "TRUE":
		return true
	case "false", "False", "FALSE":
		return false
	case "null", "~", "Null", "NULL":
		return nil
	}
	return s
}

// ---- requests

// do sends a request with a body of type ctype (nil for none); an answer of 400 or more is a *kubeError with the API
// server's message.
func (k *kubeClient) do(ctx context.Context, method, path, ctype string, body []byte) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, k.base+path, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if k.auth != nil {
		if err := k.auth(req); err != nil {
			return nil, err
		}
	}
	resp, err := k.hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 400 {
		return resp, nil
	}
	defer resp.Body.Close()
	return nil, kubeFail(resp)
}

// kubeFail is an answer of 400 or more as an error: the message of the Status it holds, else its text.
func kubeFail(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var st struct{ Message string }
	if json.Unmarshal(b, &st) != nil || st.Message == "" {
		st.Message = strings.TrimSpace(string(b))
	}
	msg := cmp.Or(st.Message, resp.Status)
	if resp.StatusCode == http.StatusUnauthorized {
		msg = "the API server didn't accept the credentials (401 " + msg + "): the token or certificate may have expired"
	}
	return &kubeError{resp.StatusCode, msg}
}

// call sends JSON (nil: no body; a []byte as it is, of type ctype) and decodes the JSON answer into out (nil: leaves it).
func (k *kubeClient) call(ctx context.Context, method, path, ctype string, body, out any) error {
	var b []byte
	switch v := body.(type) {
	case nil:
	case []byte:
		b = v
	default:
		b, _ = json.Marshal(v)
	}
	if b != nil && ctype == "" {
		ctype = "application/json"
	}
	resp, err := k.do(ctx, method, path, ctype, b)
	if err != nil {
		if kubeCode(err) == http.StatusUnauthorized && k.forget != nil {
			k.forget()
		}
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// ---- exec, over a websocket

// exec runs cmd in a pod's container ("" for its first) through the API server, on the channel protocols v5 (and v4,
// for servers before 1.30) over a websocket: stdin (nil for none) goes in, its output to stdout and stderr (with a
// TTY, all of it to stdout), and each size from resize ([cols, rows]) to its terminal. It returns the command's exit
// code once it ends.
func (k *kubeClient) exec(ctx context.Context, ns, pod, container string, cmd []string, tty bool, stdin io.Reader, stdout, stderr io.Writer, resize <-chan [2]int) (int, error) {
	q := url.Values{"command": cmd, "stdout": {"true"}, "stderr": {strconv.FormatBool(!tty)}, "tty": {strconv.FormatBool(tty)}}
	if stdin != nil {
		q.Set("stdin", "true")
	}
	if container != "" {
		q.Set("container", container)
	}
	ws, proto, err := k.websocket(ctx, "/api/v1/namespaces/"+url.PathEscape(ns)+"/pods/"+url.PathEscape(pod)+"/exec?"+q.Encode(), "v5.channel.k8s.io", "v4.channel.k8s.io")
	if err != nil {
		return 0, err
	}
	defer ws.c.Close()
	stop := context.AfterFunc(ctx, func() { ws.c.Close() })
	defer stop()
	if stdin != nil {
		go func() {
			buf := make([]byte, 32<<10)
			for {
				n, err := stdin.Read(buf)
				if n > 0 && ws.write(2, append([]byte{0}, buf[:n]...)) != nil {
					return
				}
				if err != nil {
					if proto == "v5.channel.k8s.io" {
						ws.write(2, []byte{255, 0}) // v5: stdin is closed
					}
					return
				}
			}
		}()
	}
	if resize != nil {
		go func() {
			for s := range resize {
				b, _ := json.Marshal(map[string]int{"Width": s[0], "Height": s[1]})
				if ws.write(2, append([]byte{4}, b...)) != nil {
					return
				}
			}
		}()
	}
	var status []byte
	for {
		msg, err := ws.read()
		if err == io.EOF {
			break
		}
		if err != nil {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			if status != nil { // it ended, and the connection went before the close
				break
			}
			return 0, err
		}
		if len(msg) == 0 {
			continue
		}
		switch msg[0] {
		case 1:
			stdout.Write(msg[1:])
		case 2:
			stderr.Write(msg[1:])
		case 3:
			status = append(status, msg[1:]...)
		}
	}
	return kubeExitCode(status)
}

// kubeExitCode reads the Status exec ends with on its error channel.
func kubeExitCode(status []byte) (int, error) {
	if len(bytes.TrimSpace(status)) == 0 {
		return 0, nil
	}
	var st struct {
		Status, Message, Reason string
		Details                 struct {
			Causes []struct{ Reason, Message string }
		}
	}
	if err := json.Unmarshal(status, &st); err != nil {
		return 0, fmt.Errorf("exec's status: %v", err)
	}
	if st.Status == "Success" {
		return 0, nil
	}
	if st.Reason == "NonZeroExitCode" {
		for _, c := range st.Details.Causes {
			if c.Reason == "ExitCode" {
				if n, err := strconv.Atoi(c.Message); err == nil {
					return n, nil
				}
			}
		}
	}
	return 0, errors.New(cmp.Or(st.Message, "the command failed"))
}

// kubeWS is a websocket's client end: what's written is masked, as a client's must be.
type kubeWS struct {
	c  net.Conn
	br *bufio.Reader
	mu sync.Mutex
}

// websocket opens path as a websocket with one of protos, over HTTP/1.1 (the upgrade needs it), and says which.
func (k *kubeClient) websocket(ctx context.Context, path string, protos ...string) (*kubeWS, string, error) {
	conn, err := k.dial(ctx)
	if err != nil {
		return nil, "", err
	}
	fail := func(err error) (*kubeWS, string, error) { conn.Close(); return nil, "", err }
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	} else {
		conn.SetDeadline(time.Now().Add(30 * time.Second))
	}
	if k.tls != nil {
		cfg := k.tls.Clone()
		cfg.NextProtos = []string{"http/1.1"}
		if cfg.ServerName == "" {
			u, _ := url.Parse(k.base)
			cfg.ServerName = u.Hostname()
		}
		tc := tls.Client(conn, cfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			return fail(err)
		}
		conn = tc
	}
	nonce := make([]byte, 16)
	rand.Read(nonce)
	key := base64.StdEncoding.EncodeToString(nonce)
	req, err := http.NewRequestWithContext(ctx, "GET", k.base+path, nil)
	if err != nil {
		return fail(err)
	}
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Sec-WebSocket-Key", key)
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Protocol", strings.Join(protos, ", "))
	if k.auth != nil {
		if err := k.auth(req); err != nil {
			return fail(err)
		}
	}
	if err := req.Write(conn); err != nil {
		return fail(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return fail(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer resp.Body.Close()
		return fail(kubeFail(resp))
	}
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	if resp.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(sum[:]) {
		return fail(errors.New("the API server's websocket answer doesn't match the request"))
	}
	conn.SetDeadline(time.Time{})
	return &kubeWS{c: conn, br: br}, resp.Header.Get("Sec-WebSocket-Protocol"), nil
}

// write sends one binary (2), close (8) or pong (10) frame.
func (w *kubeWS) write(op byte, p []byte) error {
	hdr := []byte{0x80 | op}
	switch n := len(p); {
	case n < 126:
		hdr = append(hdr, 0x80|byte(n))
	case n < 1<<16:
		hdr = append(hdr, 0x80|126, byte(n>>8), byte(n))
	default:
		hdr = binary.BigEndian.AppendUint64(append(hdr, 0x80|127), uint64(n))
	}
	var mask [4]byte
	rand.Read(mask[:])
	b := append(append(hdr, mask[:]...), p...)
	for i := range p {
		b[len(hdr)+4+i] ^= mask[i%4]
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err := w.c.Write(b)
	return err
}

// read returns the next whole message, answering pings; io.EOF once the server closes.
func (w *kubeWS) read() ([]byte, error) {
	var msg []byte
	for {
		var h [2]byte
		if _, err := io.ReadFull(w.br, h[:]); err != nil {
			return nil, err
		}
		n := uint64(h[1] & 0x7f)
		switch n {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(w.br, b[:]); err != nil {
				return nil, err
			}
			n = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(w.br, b[:]); err != nil {
				return nil, err
			}
			n = binary.BigEndian.Uint64(b[:])
		}
		var mask [4]byte
		masked := h[1]&0x80 != 0
		if masked {
			if _, err := io.ReadFull(w.br, mask[:]); err != nil {
				return nil, err
			}
		}
		if n > 16<<20 {
			return nil, fmt.Errorf("a websocket frame of %d bytes", n)
		}
		p := make([]byte, n)
		if _, err := io.ReadFull(w.br, p); err != nil {
			return nil, err
		}
		if masked {
			for i := range p {
				p[i] ^= mask[i%4]
			}
		}
		switch h[0] & 0x0f {
		case 8:
			w.write(8, p[:min(2, len(p))])
			return nil, io.EOF
		case 9:
			w.write(10, p)
			continue
		case 10:
			continue
		}
		msg = append(msg, p...)
		if h[0]&0x80 != 0 {
			return msg, nil
		}
	}
}
