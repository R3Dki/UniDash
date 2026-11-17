package unidash

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeIdP is an OpenID Connect provider: discovery, JWKS with an RSA, an ECDSA and an Ed25519 key, and
// a token endpoint that checks the client's secret and PKCE and signs ID tokens.
type fakeIdP struct {
	*httptest.Server
	rsa   *rsa.PrivateKey
	ec    *ecdsa.PrivateKey
	ed    ed25519.PrivateKey
	mu    sync.Mutex
	codes map[string]url.Values // code → the authorization request
	// per test: the signing key ("r1", "e1" or "d1") and changes to the token
	kid     string
	tweak   func(head, claims map[string]any)
	corrupt bool
}

func newFakeIdP(t *testing.T) *fakeIdP {
	f := &fakeIdP{codes: map[string]url.Values{}, kid: "r1"}
	f.rsa, _ = rsa.GenerateKey(rand.Reader, 2048)
	f.ec, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	_, f.ed, _ = ed25519.GenerateKey(rand.Reader)
	b64 := base64.RawURLEncoding.EncodeToString
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"issuer": f.URL, "authorization_endpoint": f.URL + "/auth", "token_endpoint": f.URL + "/token", "jwks_uri": f.URL + "/jwks"})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, r *http.Request) {
		ec, _ := f.ec.PublicKey.Bytes() // 04 || x || y
		writeJSON(w, map[string]any{"keys": []map[string]string{
			{"kty": "RSA", "kid": "r1", "use": "sig", "n": b64(f.rsa.N.Bytes()), "e": b64(big.NewInt(int64(f.rsa.E)).Bytes())},
			{"kty": "EC", "kid": "e1", "crv": "P-256", "x": b64(ec[1:33]), "y": b64(ec[33:])},
			{"kty": "OKP", "kid": "d1", "crv": "Ed25519", "x": b64(f.ed.Public().(ed25519.PublicKey))},
		}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		id, secret, _ := r.BasicAuth()
		f.mu.Lock()
		ar := f.codes[r.FormValue("code")]
		delete(f.codes, r.FormValue("code"))
		f.mu.Unlock()
		sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
		switch {
		case id != "unidash" || secret != "s3cret":
			w.WriteHeader(401)
			writeJSON(w, map[string]string{"error": "invalid_client"})
		case ar == nil || r.FormValue("redirect_uri") != ar.Get("redirect_uri") || b64(sum[:]) != ar.Get("code_challenge"):
			w.WriteHeader(400)
			writeJSON(w, map[string]string{"error": "invalid_grant"})
		default:
			writeJSON(w, map[string]string{"id_token": f.sign(ar.Get("nonce"))})
		}
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func (f *fakeIdP) sign(nonce string) string {
	alg := map[string]string{"r1": "RS256", "e1": "ES256", "d1": "EdDSA"}[f.kid]
	head := map[string]any{"alg": alg, "kid": f.kid, "typ": "JWT"}
	now := time.Now().Unix()
	claims := map[string]any{"iss": f.URL, "aud": "unidash", "sub": "1", "exp": now + 300, "iat": now, "nonce": nonce,
		"preferred_username": "Alice", "groups": []string{"ops", "Staff"}}
	if f.tweak != nil {
		f.tweak(head, claims)
	}
	hb, _ := json.Marshal(head)
	cb, _ := json.Marshal(claims)
	signed := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	digest := sha256.Sum256([]byte(signed))
	var sig []byte
	switch head["alg"] {
	case "RS256":
		sig, _ = rsa.SignPKCS1v15(rand.Reader, f.rsa, crypto.SHA256, digest[:])
	case "ES256":
		r, s, _ := ecdsa.Sign(rand.Reader, f.ec, digest[:])
		sig = append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
	case "EdDSA":
		sig = ed25519.Sign(f.ed, []byte(signed))
	}
	if f.corrupt {
		sig[5] ^= 1
	}
	return signed + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// login goes through the whole flow: UniDash sends the browser to the provider, the user logs in there
// (the code is issued), and the provider sends the browser back. change can alter the callback request.
func (f *fakeIdP) login(t *testing.T, s *Server, change func(q url.Values, c *http.Cookie)) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	s.oidcStart(rec, httptest.NewRequest("GET", "http://dash.test/login/oidc?next=/d/home", nil))
	loc, _ := url.Parse(rec.Header().Get("Location"))
	ar := loc.Query()
	if rec.Code != 302 || !strings.HasPrefix(loc.String(), f.URL+"/auth?") || ar.Get("redirect_uri") != "http://dash.test/login/oidc/callback" ||
		ar.Get("code_challenge_method") != "S256" || ar.Get("client_id") != "unidash" || ar.Get("scope") != "openid profile email" {
		t.Fatalf("start: %d %s", rec.Code, loc)
	}
	var c *http.Cookie
	for _, x := range rec.Result().Cookies() {
		if x.Name == oidcCookie && x.HttpOnly && x.SameSite == http.SameSiteLaxMode && x.MaxAge > 0 {
			c = x
		}
	}
	if c == nil {
		t.Fatal("no flow cookie")
	}
	code := rand.Text()
	f.mu.Lock()
	f.codes[code] = ar
	f.mu.Unlock()
	q := url.Values{"code": {code}, "state": {ar.Get("state")}}
	if change != nil {
		change(q, c)
	}
	req := httptest.NewRequest("GET", "http://dash.test/login/oidc/callback?"+q.Encode(), nil)
	req.AddCookie(c)
	rec = httptest.NewRecorder()
	s.oidcCallback(rec, req)
	return rec
}

func sessionOf(rec *httptest.ResponseRecorder) string {
	for _, c := range rec.Result().Cookies() {
		if c.Name == "session" {
			return c.Value
		}
	}
	return ""
}

func TestOIDC(t *testing.T) {
	f := newFakeIdP(t)
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Groups["ops"] = &Group{Modules: []string{"logs"}}
		st.Login.OIDC = OIDCSettings{Enabled: true, Issuer: f.URL + "/", ClientID: "unidash", ClientSecret: "s3cret"}
	})
	for _, kid := range []string{"r1", "e1", "d1"} {
		f.kid = kid
		rec := f.login(t, s, nil)
		if rec.Code != 302 || rec.Header().Get("Location") != "/d/home" || sessionOf(rec) == "" {
			t.Fatalf("%s: %d %s", kid, rec.Code, rec.Body)
		}
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(&http.Cookie{Name: "session", Value: sessionOf(rec)})
		if name, u := s.who(req); name != "alice" || !u.canSee("logs") || u.canSee("power") || u.Admin {
			t.Fatalf("%s: logged in as %q %+v", kid, name, u)
		}
		s.st.view(func(st *State) {
			if l := st.Logins[hashToken(sessionOf(rec))]; l == nil || !strings.HasPrefix(l.Via, "single sign-on (127.0.0.1:") || l.Expires == 0 {
				t.Fatalf("login %+v", l)
			}
		})
	}
	f.kid = "r1"
	fails := map[string]struct {
		tweak   func(head, claims map[string]any)
		corrupt bool
		change  func(q url.Values, c *http.Cookie)
	}{
		"bad state": {change: func(q url.Values, c *http.Cookie) { q.Set("state", "X"+q.Get("state")) }},
		"no cookie": {change: func(q url.Values, c *http.Cookie) { c.Name = "other" }},
		"bad verifier": {change: func(q url.Values, c *http.Cookie) { // the fake checks PKCE
			f := strings.Split(c.Value, ".")
			f[2] = "X" + f[2]
			c.Value = strings.Join(f, ".")
		}},
		"bad nonce":           {tweak: func(h, c map[string]any) { c["nonce"] = "nope" }},
		"wrong aud":           {tweak: func(h, c map[string]any) { c["aud"] = []string{"other"} }},
		"wrong azp":           {tweak: func(h, c map[string]any) { c["aud"], c["azp"] = []string{"unidash", "other"}, "other" }},
		"wrong iss":           {tweak: func(h, c map[string]any) { c["iss"] = "https://evil.example" }},
		"expired":             {tweak: func(h, c map[string]any) { c["exp"] = time.Now().Unix() - 3600 }},
		"future iat":          {tweak: func(h, c map[string]any) { c["iat"] = time.Now().Unix() + 3600 }},
		"bad signature":       {corrupt: true},
		"unknown kid":         {tweak: func(h, c map[string]any) { h["kid"] = "r9" }},
		"alg none":            {tweak: func(h, c map[string]any) { h["alg"] = "none" }},
		"alg HS256":           {tweak: func(h, c map[string]any) { h["alg"] = "HS256" }},
		"key of another type": {tweak: func(h, c map[string]any) { h["kid"] = "e1" }}, // RS256 header, EC key
		"unverified email": {tweak: func(h, c map[string]any) {
			delete(c, "preferred_username")
			c["email"], c["email_verified"] = "eve@x.org", false
		}},
		"bad user name":  {tweak: func(h, c map[string]any) { c["preferred_username"] = "Eve Smith" }},
		"provider error": {change: func(q url.Values, c *http.Cookie) { q.Set("error", "access_denied") }},
	}
	for name, c := range fails {
		f.tweak, f.corrupt = c.tweak, c.corrupt
		rec := f.login(t, s, c.change)
		if rec.Code != 401 || sessionOf(rec) != "" {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
		t.Logf("%s: %s", name, strings.TrimSpace(rec.Body.String()))
	}
	f.tweak, f.corrupt = nil, false

	// An email as the name, and no new users unless allowed.
	f.tweak = func(h, c map[string]any) {
		delete(c, "preferred_username")
		c["email"], c["email_verified"] = "Bob@Example.com", true
	}
	s.st.update(func(st *State) error { st.Login.CreateUsers = false; return nil })
	if rec := f.login(t, s, nil); rec.Code != 401 {
		t.Fatalf("made a user although that's off: %d", rec.Code)
	}
	s.st.update(func(st *State) error { st.Login.CreateUsers = true; return nil })
	if rec := f.login(t, s, nil); rec.Code != 302 {
		t.Fatalf("email login: %d %s", rec.Code, rec.Body)
	}
	s.st.view(func(st *State) {
		if u := st.Users["bob@example.com"]; u == nil || !slices.Equal(u.Groups, []string{"ops"}) || len(u.Modules) != 0 {
			t.Fatalf("bob: %+v", u)
		}
	})
}

func TestLoginSettingsSecret(t *testing.T) {
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true, Password: hashPassword("adminpass")}
		st.Users["kid"] = &User{Password: st.Users["admin"].Password}
		st.Login.OIDC = OIDCSettings{Enabled: true, Issuer: "https://id.example.com", ClientID: "u", ClientSecret: "s3cret"}
	})
	rec := httptest.NewRecorder()
	s.getLoginSettings(rec, httptest.NewRequest("GET", "http://dash.test/api/login-settings", nil))
	if strings.Contains(rec.Body.String(), "s3cret") || !strings.Contains(rec.Body.String(), `"hasSecret":true`) ||
		!strings.Contains(rec.Body.String(), "http://dash.test/login/oidc/callback") {
		t.Fatal(rec.Body)
	}
	put := func(body string) int {
		rec := httptest.NewRecorder()
		s.putLoginSettings(rec, httptest.NewRequest("PUT", "/", strings.NewReader(body)))
		return rec.Code
	}
	secret := func() (v string) { s.st.view(func(st *State) { v = st.Login.OIDC.ClientSecret }); return }
	if put(`{"adminPasswordsOnly":true,"oidc":{"enabled":true,"issuer":"https://id.example.com","clientId":"u"}}`) != 204 || secret() != "s3cret" {
		t.Fatal("an empty secret should keep it")
	}
	for _, bad := range []string{`{"proxy":{"header":"Remote-User"}}`, `{"proxy":{"header":"Remote-User","trusted":["nope"]}}`,
		`{"oidc":{"enabled":true,"issuer":"id.example.com","clientId":"u"}}`, `{"oidc":{"scopes":"profile"}}`, `{"publicUrl":"dash"}`} {
		if put(bad) != 400 {
			t.Error("accepted", bad)
		}
	}
	login := func(user string) int {
		rec := httptest.NewRecorder()
		s.login(rec, httptest.NewRequest("POST", "/", strings.NewReader(`{"user":"`+user+`","password":"adminpass"}`)))
		return rec.Code
	}
	if login("kid") != 403 || login("admin") != 204 {
		t.Fatal("passwords should be for admins only")
	}
	if put(`{"oidc":{"enabled":true,"issuer":"https://other.example.com","clientId":"u"}}`) != 204 || secret() != "" {
		t.Fatal("the secret must not go to another provider")
	}
}
