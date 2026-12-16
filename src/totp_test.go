package unidash

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestTOTPCode checks the codes against RFC 6238's SHA-1 test vectors, cut to 6 digits.
func TestTOTPCode(t *testing.T) {
	t.Parallel()
	key := []byte("12345678901234567890")
	for at, want := range map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924", 2000000000: "279037"} {
		if got := totpCode(key, at/30); got != want {
			t.Errorf("%d: %s, want %s", at, got, want)
		}
	}
	secret := b32.EncodeToString(key)
	now := time.Unix(1111111109, 0)
	if _, ok := totpCheck(secret, "081804", now, 0); !ok {
		t.Error("the right code failed")
	}
	if _, ok := totpCheck(secret, "081804", now.Add(29*time.Second), 0); !ok {
		t.Error("the step before failed")
	}
	if _, ok := totpCheck(secret, "081804", now.Add(2*time.Minute), 0); ok {
		t.Error("a code from minutes ago worked")
	}
	if _, ok := totpCheck(secret, "081804", now, now.Unix()/30); ok {
		t.Error("a used step worked again")
	}
}

// twoFA drives a test server: requests from an address, with a session cookie.
type twoFA struct {
	t    *testing.T
	h    http.Handler
	s    *Server
	addr string
}

var twoFAAddr atomic.Int64

func (c twoFA) do(method, path, session, body string, cookies ...*http.Cookie) (*httptest.ResponseRecorder, map[string]any) {
	c.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = fmt.Sprintf("192.0.2.%d:1234", twoFAAddr.Add(1)%250) // the throttle's tests are its own
	if c.addr != "" {
		req.RemoteAddr = c.addr
	}
	if session != "" {
		req.AddCookie(&http.Cookie{Name: "session", Value: session})
	}
	for _, k := range cookies {
		req.AddCookie(k)
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, req)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w, out
}

func cookie(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, k := range w.Result().Cookies() {
		if k.Name == name {
			return k
		}
	}
	return nil
}

func (c twoFA) code(user string, ahead int64) string {
	var secret string
	c.s.st.view(func(st *State) {
		if u := st.Users[user]; u.TOTP != nil {
			secret = u.TOTP.Secret
		} else {
			secret = u.TOTPNew
		}
	})
	key, _ := b32.DecodeString(secret)
	return totpCode(key, time.Now().Unix()/30+ahead)
}

// password logs in with the password: a session, or the step's answer.
func (c twoFA) password(user string, cookies ...*http.Cookie) (string, map[string]any) {
	c.t.Helper()
	w, out := c.do("POST", "/api/login", "", `{"user":"`+user+`","password":"password1"}`, cookies...)
	if k := cookie(w, "session"); k != nil && w.Code == 204 {
		return k.Value, nil
	}
	if w.Code != 200 || out["ticket"] == nil {
		c.t.Fatalf("login %s: %d %s", user, w.Code, w.Body)
	}
	return "", out
}

func (c twoFA) step(ticket, body string) (*httptest.ResponseRecorder, map[string]any) {
	c.t.Helper()
	b, _ := json.Marshal(ticket)
	return c.do("POST", "/api/login", "", `{"ticket":`+string(b)+`,`+body+`}`)
}

func TestTwoFactorLogin(t *testing.T) {
	t.Parallel()
	hash := hashPassword("password1")
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Password: hash, Admin: true}
		st.Users["alice"] = &User{Password: hash}
		st.Login.AutoLogin = true
	})
	c := twoFA{t, s.handler(), s, ""}
	sess, _ := c.password("alice")
	if sess == "" {
		t.Fatal("no session without two-factor login")
	}

	// Setting it up: a wrong first code, then the right one, which gives ten recovery codes once.
	w, setup := c.do("POST", "/api/me/2fa/setup", sess, "")
	if w.Code != 200 || len(setup["secret"].(string)) != 32 || !strings.HasPrefix(setup["qr"].(string), "<svg") || !strings.HasPrefix(setup["uri"].(string), "otpauth://totp/UniDash:alice?") {
		t.Fatalf("setup: %d %s", w.Code, w.Body)
	}
	if w, _ := c.do("POST", "/api/me/2fa/confirm", sess, `{"code":"000000"}`); w.Code != 400 {
		t.Errorf("a wrong first code: %d", w.Code)
	}
	w, conf := c.do("POST", "/api/me/2fa/confirm", sess, `{"code":"`+c.code("alice", 0)+`"}`)
	if w.Code != 200 || len(conf["recovery"].([]any)) != 10 {
		t.Fatalf("confirm: %d %s", w.Code, w.Body)
	}
	recovery := conf["recovery"].([]any)
	if _, me := c.do("GET", "/api/me", sess, ""); me["twoFactor"] != true {
		t.Error("/api/me doesn't say two-factor login is on")
	}
	if w, _ := c.do("GET", "/api/me/2fa", sess, ""); !strings.Contains(w.Body.String(), `"recoveryLeft":10`) || strings.Contains(w.Body.String(), setup["secret"].(string)) {
		t.Errorf("status: %s", w.Body)
	}
	if w, _ := c.do("POST", "/api/me/2fa/setup", sess, ""); w.Code != 400 {
		t.Errorf("setting up again while on: %d", w.Code)
	}

	// Logging in: the password gives a ticket, not a session; the code used to confirm can't be used again.
	if _, step := c.password("alice"); step["step"] != "code" {
		t.Fatalf("step: %v", step)
	}
	_, step := c.password("alice")
	ticket := step["ticket"].(string)
	if w, _ := c.step(ticket, `"code":"`+c.code("alice", 0)+`"`); w.Code != 401 || cookie(w, "session") != nil {
		t.Errorf("a code used already: %d", w.Code)
	}
	if w, _ := c.step(ticket[:len(ticket)-2]+"xx", `"code":"`+c.code("alice", 1)+`"`); w.Code != 401 {
		t.Errorf("a changed ticket: %d", w.Code)
	}
	if w, _ := c.step("YWxpY2U.1.x", `"code":"`+c.code("alice", 1)+`"`); w.Code != 401 {
		t.Errorf("an expired ticket: %d", w.Code)
	}
	next := c.code("alice", 1)
	w, _ = c.step(ticket, `"code":"`+next+`","trust":true`)
	trust := cookie(w, trustCookie)
	if w.Code != 204 || cookie(w, "session") == nil || trust == nil || trust.MaxAge != 30*24*3600 {
		t.Fatalf("code: %d %s", w.Code, w.Body)
	}
	if w, _ := c.step(ticket, `"code":"`+next+`"`); w.Code != 401 {
		t.Errorf("the same code twice: %d", w.Code)
	}
	// A trusted device skips the code, for this user only.
	if sess, _ := c.password("alice", trust); sess == "" {
		t.Error("a trusted device was asked for a code")
	}
	if _, step := c.password("admin", trust); step != nil {
		t.Error("another user's trust worked")
	}

	// Recovery codes: each once, in any case and with or without its dash.
	_, step = c.password("alice")
	rc := strings.ToUpper(strings.ReplaceAll(recovery[0].(string), "-", ""))
	if w, _ := c.step(step["ticket"].(string), `"code":"`+rc+`"`); w.Code != 204 {
		t.Errorf("a recovery code: %d %s", w.Code, w.Body)
	}
	if w, _ := c.step(step["ticket"].(string), `"code":"`+rc+`"`); w.Code != 401 {
		t.Errorf("a recovery code twice: %d", w.Code)
	}
	w, out := c.do("POST", "/api/me/2fa/recovery", sess, `{"code":"`+recovery[1].(string)+`"}`)
	if w.Code != 200 || len(out["recovery"].([]any)) != 10 {
		t.Fatalf("new recovery codes: %d %s", w.Code, w.Body)
	}
	_, step = c.password("alice")
	if w, _ := c.step(step["ticket"].(string), `"code":"`+recovery[2].(string)+`"`); w.Code != 401 {
		t.Errorf("an old recovery code after new ones: %d", w.Code)
	}
	if w, _ := c.step(step["ticket"].(string), `"code":"`+out["recovery"].([]any)[0].(string)+`"`); w.Code != 204 {
		t.Errorf("a new recovery code: %d", w.Code)
	}

	// Turning it off takes the password and a code; a token can't.
	if w, _ := c.do("POST", "/api/me/2fa/off", sess, `{"password":"wrong-one","code":"`+c.code("alice", -1)+`"}`); w.Code != 400 {
		t.Errorf("off with a wrong password: %d", w.Code)
	}
	if w, _ := c.do("POST", "/api/me/2fa/off", "", `{"password":"password1"}`); w.Code != 401 {
		t.Errorf("off without a login: %d", w.Code)
	}
	if w, _ := c.do("POST", "/api/me/2fa/off", sess, `{"password":"password1","code":"`+out["recovery"].([]any)[1].(string)+`"}`); w.Code != 204 {
		t.Errorf("off: %d %s", w.Code, w.Body)
	}
	if sess, _ := c.password("alice"); sess == "" {
		t.Error("a code was asked for after turning it off")
	}

	// An admin resets it; others can't.
	s.st.update(func(st *State) error {
		u := *st.Users["alice"]
		u.TOTP = &TOTP{Secret: newTOTPSecret()}
		st.Users["alice"] = &u
		return nil
	})
	if w, _ := c.do("DELETE", "/api/users/alice/2fa", sess, ""); w.Code != 403 {
		t.Errorf("reset by alice herself: %d", w.Code)
	}
	admin, _ := c.password("admin")
	if w, _ := c.do("DELETE", "/api/users/alice/2fa", admin, ""); w.Code != 204 {
		t.Errorf("reset: %d", w.Code)
	}
	if e := fmt.Sprint(s.auditEntries(50, "target = ?", "user:alice")); !strings.Contains(e, "Reset the two-factor login of user alice") {
		t.Errorf("the reset isn't in the audit log: %s", e)
	}
	if e := fmt.Sprint(s.auditEntries(50, "user = ?", "alice")); !strings.Contains(e, "Logged in with a recovery code") || !strings.Contains(e, "two-factor login: wrong code") {
		t.Errorf("logins in the audit log: %s", e)
	}
	if w, _ := c.do("GET", "/api/users", admin, ""); !strings.Contains(w.Body.String(), `"name":"alice"`) || strings.Contains(w.Body.String(), `"twoFactor":true`) {
		t.Errorf("users after the reset: %s", w.Body)
	}
	if sess, _ := c.password("alice"); sess == "" {
		t.Error("a code was asked for after the reset")
	}
}

// TestTwoFactorRequired: the server's setting, with and without days to put it off, an organization's, a user's own,
// and turning it off while required.
func TestTwoFactorRequired(t *testing.T) {
	t.Parallel()
	hash := hashPassword("password1")
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Password: hash, Admin: true}
		st.Users["bob"] = &User{Password: hash}
		st.Users["carol"] = &User{Password: hash}
		st.Users["dave"] = &User{Password: hash, NoMain: true, Orgs: map[int]*Membership{2: {Admin: true}}}
		st.Users["erin"] = &User{Password: hash, Require2FA: true}
		st.Orgs = map[string]*Org{"2": {Name: "Customers", Require2FA: "admins"}}
		st.Login.Require2FA = "admins"
		st.Login.Grace2FA = 7
	})
	c := twoFA{t, s.handler(), s, ""}
	if sess, _ := c.password("bob"); sess == "" {
		t.Error("bob isn't an admin, but was asked")
	}
	for _, who := range []string{"admin", "dave", "erin"} {
		if _, step := c.password(who); step["step"] != "setup" {
			t.Errorf("%s: %v", who, step)
		}
	}
	// With days to put it off: skip works, and the deadline stays where it was.
	_, step := c.password("admin")
	due := step["skipUntil"].(float64)
	if w, _ := c.step(step["ticket"].(string), `"skip":true`); w.Code != 204 || cookie(w, "session") == nil {
		t.Fatalf("skip: %d %s", w.Code, w.Body)
	}
	if _, step := c.password("admin"); step["skipUntil"].(float64) != due {
		t.Error("the deadline moved")
	}

	// Without: it must be set up now, with the step's QR code; the first code finishes the login.
	s.st.update(func(st *State) error { st.Login.Require2FA, st.Login.Grace2FA = "all", 0; return nil })
	_, step = c.password("carol")
	if step["skipUntil"] != nil || step["secret"] == nil || step["qr"] == nil {
		t.Fatalf("setup step: %v", step)
	}
	if w, _ := c.step(step["ticket"].(string), `"skip":true`); w.Code != 400 {
		t.Errorf("skip without days: %d", w.Code)
	}
	if w, _ := c.step(step["ticket"].(string), `"code":"123456"`); w.Code != 401 {
		t.Errorf("a wrong first code: %d", w.Code)
	}
	w, out := c.step(step["ticket"].(string), `"code":"`+c.code("carol", 0)+`"`)
	sess := cookie(w, "session")
	if w.Code != 200 || sess == nil || len(out["recovery"].([]any)) != 10 {
		t.Fatalf("setup at login: %d %s", w.Code, w.Body)
	}
	if w, _ := c.do("POST", "/api/me/2fa/off", sess.Value, `{"password":"password1","code":"`+c.code("carol", 1)+`"}`); w.Code != 400 || !strings.Contains(w.Body.String(), "required") {
		t.Errorf("off while required: %d %s", w.Code, w.Body)
	}
	if _, step := c.password("carol"); step["step"] != "code" {
		t.Errorf("after setup: %v", step)
	}

	// Bad settings are refused.
	admin := ""
	s.st.update(func(st *State) error { st.Login.Require2FA = ""; return nil })
	admin, _ = c.password("admin")
	if w, _ := c.do("PUT", "/api/login-settings", admin, `{"require2fa":"some"}`); w.Code != 400 {
		t.Errorf("a bad setting: %d", w.Code)
	}
	if w, _ := c.do("PUT", "/api/orgs/2", admin, `{"name":"Customers","require2fa":"everyone"}`); w.Code != 400 {
		t.Errorf("a bad organization setting: %d", w.Code)
	}
}

// TestTwoFactorThrottle: wrong codes count as failed tries, as wrong passwords do.
func TestTwoFactorThrottle(t *testing.T) {
	t.Parallel()
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Password: hashPassword("password1"), Admin: true, TOTP: &TOTP{Secret: newTOTPSecret()}}
	})
	c := twoFA{t, s.handler(), s, "192.0.2.1:1234"}
	_, step := c.password("admin")
	codes := 0
	for range 10 {
		w, _ := c.step(step["ticket"].(string), `"code":"000000"`)
		if w.Code == 429 {
			break
		}
		codes++
	}
	if codes > loginFree {
		t.Errorf("%d wrong codes before a wait", codes)
	}
}

// TestTwoFactorTwoInstances: a ticket from one instance works on another, and a code used on one doesn't work again
// on the other: they share the state, as a cluster's instances do (with PostgreSQL, set UNIDASH_TEST_PG for that).
func TestTwoFactorTwoInstances(t *testing.T) {
	t.Parallel()
	mk := func(st *store, err error) *Server {
		if err != nil {
			t.Fatal(err)
		}
		return newServer(context.Background(), st, map[string]*Module{}, "")
	}
	if os.Getenv("UNIDASH_TEST_PG") != "" {
		url := pgURL(t)
		twoInstances(t, mk(openStoreDB(t.TempDir(), url)), mk(openStoreDB(t.TempDir(), url)))
		return
	}
	st, err := openStore(t.TempDir())
	twoInstances(t, mk(st, err), mk(st, err))
}

func twoInstances(t *testing.T, a, b *Server) {
	a.st.update(func(st *State) error {
		st.Users["admin"] = &User{Password: hashPassword("password1"), Admin: true, TOTP: &TOTP{Secret: newTOTPSecret()}}
		return nil
	})
	ca, cb := twoFA{t, a.handler(), a, ""}, twoFA{t, b.handler(), b, ""}
	_, step := ca.password("admin")
	code := ca.code("admin", 0)
	b.st.update(func(*State) error { return nil }) // takes in what the other wrote, as its listener would
	if w, _ := cb.step(step["ticket"].(string), `"code":"`+code+`"`); w.Code != 204 {
		t.Fatalf("on the other instance: %d %s", w.Code, w.Body)
	}
	if w, _ := ca.step(step["ticket"].(string), `"code":"`+code+`"`); w.Code != 401 {
		t.Errorf("the code again on the first: %d", w.Code)
	}
}

// TestTwoFactorProvisioned: a users file can require two-factor login, and the secret the user then sets up stays
// when the file is read again (it's never in a file).
func TestTwoFactorProvisioned(t *testing.T) {
	t.Parallel()
	s, p, write := provTest(t)
	const hash = "pbkdf2-sha256$1$c2FsdA$a2V5"
	write("users/u.json", `[{"name":"bob","passwordHash":"`+hash+`","admin":true,"require2fa":true}]`)
	p.pass(s, true)
	s.st.update(func(st *State) error {
		u := *st.Users["bob"]
		u.TOTP = &TOTP{Secret: "SECRET"}
		st.Users["bob"] = &u
		return nil
	})
	write("users/u.json", `[{"name":"bob","passwordHash":"`+hash+`","admin":true,"require2fa":true,"modules":["system"]}]`)
	p.pass(s, true)
	s.st.view(func(st *State) {
		if u := st.Users["bob"]; u == nil || !u.Require2FA || u.TOTP == nil || u.TOTP.Secret != "SECRET" || len(u.Modules) != 1 || !requires2FA(st, u) {
			t.Errorf("bob: %+v", u)
		}
	})
}
