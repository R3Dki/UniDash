package unidash

import (
	"cmp"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	_ "crypto/sha512" // SHA-384 and SHA-512 for RS384, RS512 and ES384
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// Single sign-on with any OpenID Connect provider: the authorization code flow with PKCE, state and nonce,
// ending in the same login session as a password. The flow's secrets live in a short-lived cookie.

const oidcCookie = "oidc"

var oidcClient = &http.Client{Timeout: 10 * time.Second}

// oidcStart sends the browser to the provider. ?next= is where it ends up after logging in. ?link=1, from someone
// logged in, links their account to the identity they log in as there (ssoAccount).
func (s *Server) oidcStart(w http.ResponseWriter, r *http.Request) {
	var set LoginSettings
	s.st.view(func(st *State) { set = st.Login })
	o := set.OIDC
	linking := r.URL.Query().Get("link") != ""
	if !o.Enabled {
		ssoPage(w, http.StatusNotFound, "Single sign-on is off", "A server admin can turn it on under Server settings → Login.", linking)
		return
	}
	p, err := oidcDiscover(r.Context(), o.Issuer)
	if err != nil {
		ssoPage(w, http.StatusBadGateway, "Single sign-on failed", err.Error(), linking)
		return
	}
	state, nonce, verifier := rand.Text(), rand.Text(), rand.Text()+rand.Text() // PKCE wants 43 characters or more
	next := base64.RawURLEncoding.EncodeToString([]byte(localPath(r.URL.Query().Get("next"))))
	value := state + "." + nonce + "." + verifier + "." + next
	if linking {
		name, _ := s.who(r)
		if name == "" {
			ssoPage(w, http.StatusUnauthorized, "Single sign-on failed", "Log in first, then link single sign-on to your account.", false)
			return
		}
		value += "." + base64.RawURLEncoding.EncodeToString([]byte(name+"~"+s.linkMAC(state, name)))
	}
	http.SetCookie(w, &http.Cookie{Name: oidcCookie, Value: value, Path: "/login/oidc",
		MaxAge: 600, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: isHTTPS(r)})
	sum := sha256.Sum256([]byte(verifier))
	u, _ := url.Parse(p.AuthURL) // checked by oidcDiscover
	q := u.Query()
	for k, v := range map[string]string{"response_type": "code", "client_id": o.ClientID, "redirect_uri": baseURL(r, set) + "/login/oidc/callback",
		"scope": cmp.Or(o.Scopes, "openid profile email"), "state": state, "nonce": nonce,
		"code_challenge": base64.RawURLEncoding.EncodeToString(sum[:]), "code_challenge_method": "S256"} {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// linkMAC signs a link request for its login's state, so a flow cookie that anyone else set (from a sibling domain,
// say) can't make the callback link someone's account to another identity.
func (s *Server) linkMAC(state, user string) string {
	var key string
	s.st.view(func(st *State) { key = st.PageKey })
	if key == "" {
		key = s.makePageKey() // oncall.go: the server's own key, shared by a cluster
	}
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte("sso-link\x00" + state + "\x00" + user))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// oidcCallback is where the provider sends the browser back with a code.
func (s *Server) oidcCallback(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: oidcCookie, Path: "/login/oidc", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: isHTTPS(r)})
	name, next, via, err := s.oidcLogin(r)
	if err == nil {
		_, err = s.session(w, r, name, via, false, nil)
	}
	c, _ := r.Cookie(oidcCookie)
	linking := c != nil && strings.Count(c.Value, ".") == 4 // the flow cookie of a link request has a fifth field
	if err != nil {
		s.logAudit(auditEntry{User: name, Device: device(r), What: "Failed to log in with single sign-on", Error: err.Error()})
		ssoPage(w, http.StatusUnauthorized, "Single sign-on failed", err.Error(), linking)
		return
	}
	s.logAudit(auditEntry{User: name, Device: device(r), What: "Logged in with " + via, OK: true})
	if linking {
		ssoPage(w, http.StatusOK, "Single sign-on is linked", "From now on you can log in as "+name+" with "+via+".", true)
		return
	}
	http.Redirect(w, r, next, http.StatusFound)
}

// ssoPage answers the browser at the end of a single sign-on round trip with a page in the app's style: what
// happened, and a link back to logging in or, when linking, to Your account (app.js opens either).
func ssoPage(w http.ResponseWriter, code int, title, msg string, account bool) {
	href, back := "/?login", "Back to log in"
	if account {
		href, back = "/?account", "Back to your account"
	}
	esc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	fmt.Fprintf(w, `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>%s · UniDash</title>
<link rel="stylesheet" href="/static/theme.css">
<link rel="stylesheet" href="/static/style.css">
</head>
<body class="home">
<main id="main"><div class="empty" role="status"><h2>%[1]s</h2><p>%s</p><a href="%s">%s</a></div></main>
</body>
</html>
`, esc(title), esc(msg), href, back)
}

// oidcLogin checks the provider's answer and returns the user it logs in, where to go next, and how.
func (s *Server) oidcLogin(r *http.Request) (name, next, via string, err error) {
	var set LoginSettings
	s.st.view(func(st *State) { set = st.Login })
	o, q := set.OIDC, r.URL.Query()
	if !o.Enabled {
		return "", "", "", errors.New("single sign-on is off")
	}
	if e := q.Get("error"); e != "" {
		return "", "", "", fmt.Errorf("the provider said %s", strings.TrimSpace(clip(e, 100)+" "+clip(q.Get("error_description"), 200)))
	}
	c, err := r.Cookie(oidcCookie)
	if err != nil {
		return "", "", "", errors.New("the login took too long, or started in another browser; try again")
	}
	f := strings.Split(c.Value, ".")
	if len(f) != 4 && len(f) != 5 || subtle.ConstantTimeCompare([]byte(f[0]), []byte(q.Get("state"))) != 1 {
		return "", "", "", errors.New("the answer doesn't belong to this login (state); try again")
	}
	nb, _ := base64.RawURLEncoding.DecodeString(f[3])
	link := "" // the logged-in user linking their account
	if len(f) == 5 {
		b, _ := base64.RawURLEncoding.DecodeString(f[4])
		user, mac, _ := strings.Cut(string(b), "~")
		if !hmac.Equal([]byte(mac), []byte(s.linkMAC(f[0], user))) {
			return "", "", "", errors.New("the request to link your account isn't valid; try again")
		}
		link = user
	}
	p, err := oidcDiscover(r.Context(), o.Issuer)
	if err != nil {
		return "", "", "", err
	}
	tok, err := oidcExchange(r.Context(), p, o, q.Get("code"), f[2], baseURL(r, set)+"/login/oidc/callback")
	if err != nil {
		return "", "", "", err
	}
	claims, err := p.verify(r.Context(), tok, o.ClientID, f[1], time.Now())
	if err != nil {
		return "", "", "", err
	}
	claim := cmp.Or(o.UserClaim, "preferred_username")
	raw, _ := claims[claim].(string)
	if raw == "" && o.UserClaim == "" {
		claim = "email"
		raw, _ = claims[claim].(string)
	}
	sub, _ := claims["sub"].(string)
	switch {
	case raw == "":
		return "", "", "", fmt.Errorf("the ID token has no %s claim", claim)
	case claim == "email" && claims["email_verified"] != true && claims["email_verified"] != "true": // some send it as a string
		return "", "", "", errors.New("the provider doesn't say it verified the email address (email_verified)")
	case sub == "":
		return "", "", "", errors.New("the ID token has no sub claim")
	case link != "" && strings.ToLower(raw) != link:
		return "", "", "", fmt.Errorf("the provider says you're %s, not %s: log in there as yourself", clip(raw, 64), link)
	}
	groups, has := claimStrings(claims[cmp.Or(o.GroupsClaim, "groups")])
	via = "single sign-on"
	if u, err := url.Parse(p.Issuer); err == nil {
		via += " (" + u.Host + ")"
	}
	name, _, err = s.ssoAccount(r, raw, groups, has, "single sign-on", p.Issuer+" "+sub, link != "")
	return name, localPath(string(nb)), via, err
}

// ssoAccount finds the account a provider or proxy logs in as raw, or makes one when that's allowed (with
// no permissions of its own). With sync, its groups become those given, mapped to UniDash groups.
//
// id is the provider's issuer and subject (single sign-on; "" for the proxy). An account is tied to it (User.SSO) at
// its first single sign-on, so someone who later takes that name at the provider doesn't log in as it. An account
// with a password is logged into only once linked: by its user logged in (link), or by an admin letting its next
// single sign-on link it (SSO "*"). Another issuer (a server admin changed the provider) ties it again, but a
// password account has to be linked again.
func (s *Server) ssoAccount(r *http.Request, raw string, groups []string, sync bool, via, id string, link bool) (string, *User, error) {
	name := strings.ToLower(raw)
	if !userRe.MatchString(name) {
		return "", nil, fmt.Errorf("%q can't be a UniDash user name", clip(raw, 64))
	}
	issuer, _, _ := strings.Cut(id, " ")
	refused := func(u *User) error {
		iss, _, _ := strings.Cut(u.SSO, " ")
		switch {
		case id == "" || link || u.SSO == "*" || u.SSO == id:
			return nil
		case u.SSO != "" && iss == issuer:
			return fmt.Errorf("the account %s belongs to another identity at the provider", name)
		case u.Password != "":
			return fmt.Errorf("the account %s has a password and isn't linked to single sign-on: log in with the password and link it under Your account, or ask an admin", name)
		}
		return nil
	}
	var u *User
	same := false
	s.st.view(func(st *State) {
		u = st.Users[name]
		same = u != nil && (id == "" || u.SSO == id) && (!sync || u.locked() != nil || sameGroups(st, u, mapGroups(st, groups))) // a provisioned user's groups are its file's
	})
	if same {
		return name, u, nil
	}
	created, linked := false, false
	err := s.st.update(func(st *State) error {
		nu := &User{Modules: []string{}, Actions: []string{}, Dashboards: map[string]string{}}
		old := st.Users[name]
		switch {
		case old != nil && refused(old) != nil:
			return refused(old)
		case old != nil:
			linked = link && old.SSO != id
			*nu = *old
		case !st.Login.CreateUsers:
			return fmt.Errorf("there's no user %s, and new users aren't made on first login", name)
		default:
			if err := usersQuota(st, 1); err != nil { // quota.go: a new user is in organization 1
				return err
			}
			created = true
		}
		if id != "" {
			nu.SSO = id
		}
		if sync && nu.locked() == nil { // a provisioned user's groups are its file's
			nu = ssoGroups(st, nu, mapGroups(st, groups)) // orgs.go: each organization's in its membership
			// A membership a group gives counts against the organization's users limit too.
			for org := range nu.Orgs {
				if (old == nil || old.Orgs[org] == nil) && usersQuota(st, org) != nil {
					delete(nu.Orgs, org)
				}
			}
		}
		st.Users[name], u = nu, nu
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	if created {
		s.logAudit(auditEntry{User: name, Device: device(r), What: "Made user " + name + " on first login through " + via, Target: "user:" + name, OK: true})
	}
	if linked {
		s.logAudit(auditEntry{User: name, Device: device(r), What: "Linked their account to " + via, Target: "user:" + name, OK: true})
	}
	return name, u, nil
}

// claimStrings reads a claim that is a list of strings, or one string. ok says whether it was there.
func claimStrings(v any) (out []string, ok bool) {
	switch v := v.(type) {
	case string:
		return []string{v}, true
	case []any:
		for _, x := range v {
			if s, isStr := x.(string); isStr {
				out = append(out, s)
			}
		}
		return out, true
	}
	return nil, false
}

// localPath returns p if it's a path on this server, else "/", so ?next= can't send anyone elsewhere.
// Browsers drop tabs and newlines from addresses and read \ as /, so "/\t/evil.example" would become "//evil.example".
func localPath(p string) string {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsFunc(p, func(c rune) bool { return c < 0x20 || c == 0x7f || c == '\\' }) {
		return "/"
	}
	return p
}

// ---- the provider: discovery, keys, token exchange, ID token checks

type oidcProvider struct {
	Issuer      string   `json:"issuer"`
	AuthURL     string   `json:"authorization_endpoint"`
	TokenURL    string   `json:"token_endpoint"`
	JWKSURL     string   `json:"jwks_uri"`
	AuthMethods []string `json:"token_endpoint_auth_methods_supported"`

	fetched time.Time
	mu      sync.Mutex
	keys    []jwk
	keysAt  time.Time
}

type jwk struct {
	Kty, Kid, Use, Alg, Crv, N, E, X, Y string
}

var oidcCache = struct {
	sync.Mutex
	m map[string]*oidcProvider
}{m: map[string]*oidcProvider{}}

// oidcDiscover reads the issuer's /.well-known/openid-configuration, kept for an hour.
func oidcDiscover(ctx context.Context, issuer string) (*oidcProvider, error) {
	issuer = strings.TrimRight(issuer, "/")
	oidcCache.Lock()
	defer oidcCache.Unlock()
	if p := oidcCache.m[issuer]; p != nil && time.Since(p.fetched) < time.Hour {
		return p, nil
	}
	p := &oidcProvider{}
	if err := getJSON(ctx, issuer+"/.well-known/openid-configuration", p); err != nil {
		return nil, fmt.Errorf("reading the provider's settings: %w", err)
	}
	if strings.TrimRight(p.Issuer, "/") != issuer {
		return nil, fmt.Errorf("the provider calls itself %q, not %q", clip(p.Issuer, 100), issuer)
	}
	if !webURL(p.AuthURL) || !webURL(p.TokenURL) || !webURL(p.JWKSURL) {
		return nil, errors.New("the provider's settings lack an endpoint")
	}
	p.fetched = time.Now()
	oidcCache.m[issuer] = p
	return p, nil
}

func webURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}

func getJSON(ctx context.Context, url string, v any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := oidcClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", url, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v)
}

// oidcExchange trades the code for the ID token, with the PKCE verifier and, for a confidential client,
// the secret (HTTP basic auth unless the provider only takes it in the form).
func oidcExchange(ctx context.Context, p *oidcProvider, o OIDCSettings, code, verifier, redirect string) (string, error) {
	if code == "" {
		return "", errors.New("the provider sent no code")
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}, "code_verifier": {verifier}}
	basic := o.ClientSecret != "" && (len(p.AuthMethods) == 0 || slices.Contains(p.AuthMethods, "client_secret_basic"))
	if !basic {
		form.Set("client_id", o.ClientID)
		if o.ClientSecret != "" {
			form.Set("client_secret", o.ClientSecret)
		}
	}
	req, err := http.NewRequestWithContext(ctx, "POST", p.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if basic {
		req.SetBasicAuth(url.QueryEscape(o.ClientID), url.QueryEscape(o.ClientSecret))
	}
	resp, err := oidcClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("reaching the provider: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
		Desc    string `json:"error_description"`
	}
	json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
	switch {
	case out.Error != "":
		return "", fmt.Errorf("the provider refused the code: %s %s", clip(out.Error, 100), clip(out.Desc, 200))
	case resp.StatusCode != http.StatusOK:
		return "", fmt.Errorf("the provider's token endpoint answered %s", resp.Status)
	case out.IDToken == "":
		return "", errors.New("the provider sent no ID token; are the scopes missing openid?")
	}
	return out.IDToken, nil
}

var oidcAlgs = map[string]crypto.Hash{"RS256": crypto.SHA256, "RS384": crypto.SHA384, "RS512": crypto.SHA512,
	"ES256": crypto.SHA256, "ES384": crypto.SHA384, "EdDSA": 0}

// verify checks an ID token's signature against the provider's keys and its claims (iss, aud, azp, exp,
// iat, nonce), and returns the claims.
func (p *oidcProvider) verify(ctx context.Context, token, clientID, nonce string, now time.Time) (map[string]any, error) {
	f := strings.Split(token, ".")
	if len(f) != 3 {
		return nil, errors.New("the ID token isn't a signed JWT")
	}
	var head struct{ Alg, Kid string }
	hb, err1 := base64.RawURLEncoding.DecodeString(f[0])
	pb, err2 := base64.RawURLEncoding.DecodeString(f[1])
	sig, err3 := base64.RawURLEncoding.DecodeString(f[2])
	claims := map[string]any{}
	if err := errors.Join(err1, err2, err3, json.Unmarshal(hb, &head), json.Unmarshal(pb, &claims)); err != nil {
		return nil, errors.New("the ID token is malformed")
	}
	if _, ok := oidcAlgs[head.Alg]; !ok {
		return nil, fmt.Errorf("the ID token's algorithm %q isn't accepted", clip(head.Alg, 20))
	}
	keys := p.keysFor(ctx, head.Kid, head.Alg)
	if len(keys) == 0 {
		return nil, fmt.Errorf("the provider has no %s key %q", head.Alg, clip(head.Kid, 100))
	}
	if !slices.ContainsFunc(keys, func(k crypto.PublicKey) bool { return verifySig(k, head.Alg, []byte(f[0]+"."+f[1]), sig) }) {
		return nil, errors.New("the ID token's signature is wrong")
	}
	str := func(k string) string { s, _ := claims[k].(string); return s }
	aud, _ := claimStrings(claims["aud"])
	exp, okExp := claims["exp"].(float64)
	iat, okIat := claims["iat"].(float64)
	t := float64(now.Unix())
	switch {
	case str("iss") != p.Issuer:
		return nil, errors.New("the ID token is from another issuer")
	case !slices.Contains(aud, clientID) || str("azp") != "" && str("azp") != clientID:
		return nil, errors.New("the ID token is for another client")
	case !okExp || t > exp+60: // a minute for clocks that differ
		return nil, errors.New("the ID token has expired")
	case !okIat || iat > t+60:
		return nil, errors.New("the ID token's issue time is missing or in the future")
	case subtle.ConstantTimeCompare([]byte(str("nonce")), []byte(nonce)) != 1:
		return nil, errors.New("the ID token doesn't belong to this login (nonce)")
	}
	return claims, nil
}

// keysFor returns the provider's keys that can check a token with this kid and alg. It reads the JWKS
// again for a kid it doesn't know, at most once a minute, so rotated keys are picked up.
func (p *oidcProvider) keysFor(ctx context.Context, kid, alg string) []crypto.PublicKey {
	p.mu.Lock()
	defer p.mu.Unlock()
	for {
		var out []crypto.PublicKey
		for _, k := range p.keys {
			if (kid == "" || k.Kid == kid) && (k.Alg == "" || k.Alg == alg) && (k.Use == "" || k.Use == "sig") {
				if pub := k.public(alg); pub != nil {
					out = append(out, pub)
				}
			}
		}
		if len(out) > 0 || time.Since(p.keysAt) < time.Minute {
			return out
		}
		var set struct{ Keys []jwk }
		p.keysAt = time.Now()
		if getJSON(ctx, p.JWKSURL, &set) == nil {
			p.keys = set.Keys
		}
	}
}

// public returns the key for alg, or nil if it's of another type or broken.
func (k jwk) public(alg string) crypto.PublicKey {
	b64 := func(s string) []byte { b, _ := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "=")); return b }
	switch {
	case k.Kty == "RSA" && strings.HasPrefix(alg, "RS"):
		n, e := b64(k.N), b64(k.E)
		if len(n) < 256 || len(e) == 0 || len(e) > 4 { // 2048 bits at least
			return nil
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	case k.Kty == "EC" && (alg == "ES256" && k.Crv == "P-256" || alg == "ES384" && k.Crv == "P-384"):
		curve := elliptic.P256()
		if k.Crv == "P-384" {
			curve = elliptic.P384()
		}
		pub, err := ecdsa.ParseUncompressedPublicKey(curve, slices.Concat([]byte{4}, b64(k.X), b64(k.Y)))
		if err != nil {
			return nil
		}
		return pub
	case k.Kty == "OKP" && k.Crv == "Ed25519" && alg == "EdDSA":
		if x := b64(k.X); len(x) == ed25519.PublicKeySize {
			return ed25519.PublicKey(x)
		}
	}
	return nil
}

func verifySig(key crypto.PublicKey, alg string, signed, sig []byte) bool {
	digest := func() []byte {
		h := oidcAlgs[alg].New()
		h.Write(signed)
		return h.Sum(nil)
	}
	switch key := key.(type) {
	case *rsa.PublicKey:
		return rsa.VerifyPKCS1v15(key, oidcAlgs[alg], digest(), sig) == nil
	case *ecdsa.PublicKey:
		n := (key.Curve.Params().BitSize + 7) / 8
		return len(sig) == 2*n && ecdsa.Verify(key, digest(), new(big.Int).SetBytes(sig[:n]), new(big.Int).SetBytes(sig[n:]))
	case ed25519.PublicKey:
		return ed25519.Verify(key, signed, sig)
	}
	return false
}
