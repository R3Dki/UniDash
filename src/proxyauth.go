package unidash

import (
	"net/http"
	"net/netip"
	"strings"
)

// trustedProxy says whether r comes straight from one of the addresses or CIDRs in trusted. Only such a
// request's login headers, X-Forwarded-Host and X-Forwarded-Proto are believed.
func trustedProxy(trusted []string, r *http.Request) bool {
	ip, err := netip.ParseAddr(remoteHost(r))
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	for _, t := range trusted {
		if p, err := netip.ParsePrefix(t); err == nil && p.Contains(ip) {
			return true
		}
		if a, err := netip.ParseAddr(t); err == nil && a.Unmap() == ip {
			return true
		}
	}
	return false
}

// proxyUser is who a trusted reverse proxy says r is from, in the header set under Login. ok is false when
// proxy login is off, r isn't from a trusted proxy or lacks the header; then other logins apply. A header
// naming a user who can't log in gives ok with no user: it fails closed.
func (s *Server) proxyUser(r *http.Request) (name string, u *User, ok bool) {
	if s.peerAuth(r) != "" { // another instance says who it's for in X-Unidash-As, or it's for nobody
		return "", nil, false
	}
	var p ProxySettings
	s.st.view(func(st *State) { p = st.Login.Proxy })
	if p.Header == "" || !trustedProxy(p.Trusted, r) {
		return "", nil, false
	}
	raw := strings.TrimSpace(r.Header.Get(p.Header))
	if raw == "" {
		return "", nil, false
	}
	var groups []string
	if p.GroupsHeader != "" {
		for _, v := range r.Header.Values(p.GroupsHeader) {
			groups = append(groups, strings.FieldsFunc(v, func(c rune) bool { return c == ',' || c == '|' })...) // Authentik uses |
		}
	}
	name, u, err := s.ssoAccount(r, raw, groups, p.GroupsHeader != "", "the proxy", "", false)
	if err != nil {
		return "", nil, true
	}
	return name, u, true
}

// baseURL is the address people open this server at, for the single sign-on redirect: the public address
// setting, else the request's host, or the one a trusted proxy forwards.
func baseURL(r *http.Request, set LoginSettings) string {
	if set.PublicURL != "" {
		return strings.TrimRight(set.PublicURL, "/")
	}
	scheme, host := "http", r.Host
	if r.TLS != nil {
		scheme = "https"
	}
	if trustedProxy(set.Proxy.Trusted, r) {
		if h, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Host"), ","); h != "" {
			host = strings.TrimSpace(h)
		}
		if p := r.Header.Get("X-Forwarded-Proto"); p == "http" || p == "https" {
			scheme = p
		}
	}
	return scheme + "://" + host
}
