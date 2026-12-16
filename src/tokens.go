package unidash

import (
	"crypto/rand"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
)

// API tokens (Server settings → Tokens): admins create them for a user, with a scope and an
// expiry; the secret is shown once. A token acts in the organization it was made in (orgs.go).

// apiTokenOf returns the API token a request carries: a bearer token starting "udt_", or the
// password of basic auth (any user name), which is how Grafana and log shippers send one.
func apiTokenOf(r *http.Request) string {
	if t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && strings.HasPrefix(t, "udt_") {
		return t
	}
	if _, p, ok := r.BasicAuth(); ok && strings.HasPrefix(p, "udt_") {
		return p
	}
	return ""
}

// byKey says whether a request authenticates with a key rather than a person's login: an API token, or a
// server source's or the server's own key.
func byKey(r *http.Request) bool {
	return apiTokenOf(r) != "" || strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ")
}

// tokenOf returns a copy of the valid API token r carries, or nil.
func (s *Server) tokenOf(r *http.Request) *APIToken {
	t := apiTokenOf(r)
	if t == "" {
		return nil
	}
	var out *APIToken
	now := time.Now().Unix()
	s.st.view(func(st *State) {
		if tok := st.Tokens[hashToken(t)]; tok != nil && (tok.Expires == 0 || now < tok.Expires) {
			c := *tok
			out = &c
		}
	})
	return out
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	out := []*APIToken{} // [] rather than null for none
	org := s.orgOf(r)
	s.st.view(func(st *State) {
		for _, t := range st.Tokens {
			if !sameOrg(org, orgID(t.Org)) {
				continue
			}
			c := *t
			out = append(out, &c)
		}
	})
	slices.SortFunc(out, func(a, b *APIToken) int { return strings.Compare(a.Name+a.ID, b.Name+b.ID) })
	writeJSON(w, map[string]any{"tokens": out})
}

// createToken makes a token: {"name", "user", "scope": "read"|"full", "days": 0 = never expires}.
func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name, User, Scope string
		Days              int
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Name = clip(strings.TrimSpace(in.Name), 100)
	if in.Scope == "" {
		in.Scope = "read"
	}
	if in.Name == "" || in.Scope != "read" && in.Scope != "full" || in.Days < 0 || in.Days > 3650 {
		http.Error(w, `give a name, a scope ("read" or "full") and days until it expires (0 = never)`, http.StatusBadRequest)
		return
	}
	secret := "udt_" + rand.Text()
	t := &APIToken{ID: rand.Text()[:8], Name: in.Name, User: in.User, Scope: in.Scope, Created: time.Now().Unix(), Org: orgTag(s.orgOf(r))}
	if in.Days > 0 {
		t.Expires = time.Now().AddDate(0, 0, in.Days).Unix()
	}
	if mine := s.tokenOf(r); mine != nil && mine.Expires != 0 && (t.Expires == 0 || t.Expires > mine.Expires) {
		t.Expires = mine.Expires // a token can't make one that outlives it; its scope is full already, or it couldn't POST
	}
	_, me := s.who(r)
	err := s.st.update(func(st *State) error {
		switch target := st.Users[in.User]; {
		case target != nil && target.Admin && !me.isServerAdmin(): // orgs.go
			return errors.New("only a server admin can make a token for a server admin")
		case target == nil || st.OrgsOn && !mayActAs(me, target, orgID(t.Org)):
			return errors.New("no such user")
		}
		if len(st.Tokens) >= 1000 {
			return errors.New("too many tokens")
		}
		st.Tokens[hashToken(secret)] = t
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	writeJSON(w, map[string]any{"token": secret, "id": t.ID})
}

func (s *Server) deleteToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	org := s.orgOf(r)
	err := s.st.update(func(st *State) error {
		for h, t := range st.Tokens {
			if t.ID == id && sameOrg(org, orgID(t.Org)) {
				delete(st.Tokens, h)
				return nil
			}
		}
		return errNotFound
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
