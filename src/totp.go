package unidash

// Two-factor login with one-time codes from an authenticator app (RFC 6238 TOTP: HMAC-SHA1, 6 digits, 30-second
// steps, one step either way for clocks that drift). Optional per user, or required by Settings → Login or an
// organization for everyone or for admins. Only for logging in with a password: single sign-on and a login proxy
// leave it to their provider, and API tokens are unaffected.
//
// A right password answers with a step instead of a session: "code", or "setup" where it's required and not set up
// yet. The step's ticket is signed with the server's key (st.PageKey, shared by a cluster) and names the user and their
// password's hash, so it works on any instance and ends with a new password. Each code works once: the last step
// used is saved with the user, in the same state update that checks it, and updates are one at a time across a
// cluster (pgstate.go's advisory lock). Ten recovery codes, kept as hashes, each work once instead of a code.
// "Trust this device" is a signed cookie for 30 days, which a new password or a new secret ends.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// TOTP is a user's two-factor login. The secret never leaves the server once set up; it's kept in the state like
// the other secrets (state.json is mode 600, or the cluster's database).
type TOTP struct {
	Secret   string   `json:"secret"`             // base32
	Last     int64    `json:"last"`               // the last 30-second step whose code was used
	Recovery []string `json:"recovery,omitempty"` // sha256 of the recovery codes not used yet
	Since    int64    `json:"since"`
}

const (
	totpTicketLife = 5 * time.Minute
	totpTrustDays  = 30
	trustCookie    = "unidash_trust"
)

var (
	errWrongCode = errors.New("wrong code")
	b32          = base32.StdEncoding.WithPadding(base32.NoPadding)
)

func newTOTPSecret() string {
	k := make([]byte, 20)
	rand.Read(k)
	return b32.EncodeToString(k)
}

// totpCode is the code for a 30-second step.
func totpCode(key []byte, step int64) string {
	m := hmac.New(sha1.New, key)
	m.Write(binary.BigEndian.AppendUint64(nil, uint64(step)))
	sum := m.Sum(nil)
	o := sum[19] & 15
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[o:])&0x7fffffff%1_000_000)
}

// totpCheck returns the step code is right for at now, one either way, if it's later than last.
func totpCheck(secret, code string, now time.Time, last int64) (int64, bool) {
	key, err := b32.DecodeString(secret)
	if err != nil || len(code) != 6 {
		return 0, false
	}
	cur := now.Unix() / 30
	for st := cur - 1; st <= cur+1; st++ {
		if st > last && hmac.Equal([]byte(totpCode(key, st)), []byte(code)) {
			return st, true
		}
	}
	return 0, false
}

func cleanCode(c string) string {
	return strings.ToLower(strings.NewReplacer(" ", "", "-", "").Replace(c))
}

// newRecovery makes ten recovery codes, like "k3x9p-q7m2w", and their hashes.
func newRecovery() (codes, hashes []string) {
	for range 10 {
		c := strings.ToLower(rand.Text()[:10])
		codes, hashes = append(codes, c[:5]+"-"+c[5:]), append(hashes, hashToken(c))
	}
	return codes, hashes
}

// use checks a code or a recovery code and returns the TOTP with it used up, and whether it was a recovery code.
func (t *TOTP) use(code string, now time.Time) (*TOTP, bool, error) {
	code = cleanCode(code)
	c := *t
	if step, ok := totpCheck(t.Secret, code, now, t.Last); ok {
		c.Last = step
		return &c, false, nil
	}
	if i := slices.Index(t.Recovery, hashToken(code)); i >= 0 && len(code) == 10 {
		c.Recovery = slices.Delete(slices.Clone(t.Recovery), i, i+1)
		return &c, true, nil
	}
	return nil, false, errWrongCode
}

// requires2FA says whether u must use two-factor login: the server's setting, an organization's they're in, or
// their own (from a provisioning file or Settings → Users).
func requires2FA(st *State, u *User) bool {
	need := func(req string, admin bool) bool { return req == "all" || req == "admins" && admin }
	if u.Require2FA || need(st.Login.Require2FA, u.Admin || u.OrgAdmin) {
		return true
	}
	if o := st.Orgs["1"]; o != nil && !u.NoMain && need(o.Require2FA, u.Admin || u.OrgAdmin) {
		return true
	}
	for id, m := range u.Orgs {
		if o := st.Orgs[strconv.Itoa(id)]; o != nil && m != nil && need(o.Require2FA, m.Admin) {
			return true
		}
	}
	return false
}

func check2FAReq(v string) error {
	if v != "" && v != "admins" && v != "all" {
		return errors.New(`who must use two-factor login is "", "admins" or "all"`)
	}
	return nil
}

// ---- signed tickets and trusted devices

func (s *Server) sign(parts ...string) string {
	var key string
	s.st.view(func(st *State) { key = st.PageKey })
	if key == "" {
		key = s.makePageKey() // oncall.go: the server's own key, shared by a cluster
	}
	return base64.RawURLEncoding.EncodeToString(hmacSHA256([]byte(key), strings.Join(parts, "\x00")))
}

// signed makes "<user>.<expires>.<signature>" over what, the user, the time and more.
func (s *Server) signed(what, user string, exp time.Time, more ...string) string {
	u, e := base64.RawURLEncoding.EncodeToString([]byte(user)), strconv.FormatInt(exp.Unix(), 10)
	return u + "." + e + "." + s.sign(append([]string{what, user, e}, more...)...)
}

// signedUser reads what signed made: the user, if it hasn't expired. more gives what else it must be signed over.
func (s *Server) signedUser(v, what string, more func(user string) []string) (string, bool) {
	p := strings.Split(v, ".")
	if len(p) != 3 {
		return "", false
	}
	u, err1 := base64.RawURLEncoding.DecodeString(p[0])
	exp, err2 := strconv.ParseInt(p[1], 10, 64)
	if err1 != nil || err2 != nil || time.Now().Unix() >= exp {
		return "", false
	}
	want := s.sign(append([]string{what, string(u), p[1]}, more(string(u))...)...)
	return string(u), hmac.Equal([]byte(want), []byte(p[2]))
}

// userSecrets returns what a ticket and a trusted device are signed over: the password's hash and the TOTP secret.
func (s *Server) userSecrets(user string) (hash, secret string) {
	s.st.view(func(st *State) {
		if u := st.Users[user]; u != nil {
			hash = u.Password
			if u.TOTP != nil {
				secret = u.TOTP.Secret
			}
		}
	})
	return hash, secret
}

func (s *Server) trusted(r *http.Request, user string) bool {
	c, err := r.Cookie(trustCookie)
	if err != nil {
		return false
	}
	u, ok := s.signedUser(c.Value, "2fa-trust", func(u string) []string { h, sec := s.userSecrets(u); return []string{h, sec} })
	return ok && u == user
}

// ---- logging in

// login2FA answers a right password with the code or setup step, or says the login goes on without one (false).
func (s *Server) login2FA(w http.ResponseWriter, r *http.Request, user, hash string) bool {
	var on, req bool
	var due int64
	s.st.view(func(st *State) {
		if u := st.Users[user]; u != nil {
			on, req = u.TOTP != nil, requires2FA(st, u)
		}
	})
	switch {
	case !on && !req, on && s.trusted(r, user):
		return false
	case on:
		writeJSON(w, map[string]any{"step": "code", "ticket": s.signed("2fa-ticket", user, time.Now().Add(totpTicketLife), hash)})
		return true
	}
	secret, now := newTOTPSecret(), time.Now()
	err := s.st.update(func(st *State) error {
		u := st.Users[user]
		if u == nil || u.Password != hash || u.TOTP != nil {
			return errors.New("the user just changed, try again")
		}
		nu := *u
		nu.TOTPNew = secret
		if nu.TOTPDue == 0 {
			nu.TOTPDue = now.Unix() + int64(st.Login.Grace2FA)*86400
		}
		due = nu.TOTPDue
		st.Users[user] = &nu
		return nil
	})
	if err != nil {
		httpError(w, err)
		return true
	}
	out := s.setupInfo(user, secret)
	out["step"], out["ticket"] = "setup", s.signed("2fa-ticket", user, now.Add(totpTicketLife), hash)
	if now.Unix() < due {
		out["skipUntil"] = due
	}
	writeJSON(w, out)
	return true
}

// setupInfo is what an authenticator app needs: the secret as text, its otpauth:// link, and that as a QR code.
func (s *Server) setupInfo(user, secret string) map[string]any {
	issuer, pub := "UniDash", ""
	s.st.view(func(st *State) { pub = st.Login.PublicURL })
	if u, err := url.Parse(pub); err == nil && u.Hostname() != "" { // which server, for those with several
		issuer += " " + u.Hostname()
	}
	link := "otpauth://totp/" + url.PathEscape(issuer+":"+user) + "?" + url.Values{"secret": {secret}, "issuer": {issuer}}.Encode()
	qr, _ := qrSVG(link)
	return map[string]any{"secret": secret, "uri": link, "qr": qr}
}

type loginStep struct {
	Ticket, Code string
	Trust, Skip  bool
}

// loginCode is a login's second step: a code, a recovery code, the first code of a required setup, or putting the
// setup off while that's allowed.
func (s *Server) loginCode(w http.ResponseWriter, r *http.Request, in loginStep, remember bool) {
	user, ok := s.signedUser(in.Ticket, "2fa-ticket", func(u string) []string { h, _ := s.userSecrets(u); return []string{h} })
	keys := loginKeys(user, s.clientAddr(r))
	now := time.Now()
	if wait := s.logins.try(now, keys); wait > 0 { // the same tries as passwords
		tooMany(w, wait)
		return
	}
	if !ok {
		http.Error(w, "this login took too long or the password changed: log in again", http.StatusUnauthorized)
		return
	}
	hash, _ := s.userSecrets(user)
	var recovery []string
	var byRecovery, skipped bool
	auto := false
	err := s.st.update(func(st *State) error {
		auto = st.Login.AutoLogin
		u := st.Users[user]
		if u == nil || u.Password != hash {
			return errors.New("the user just changed: log in again")
		}
		nu := *u
		switch {
		case in.Skip:
			if u.TOTP != nil || now.Unix() >= u.TOTPDue {
				return errors.New("two-factor login can't be put off any longer: set it up")
			}
			skipped = true
			return nil
		case u.TOTP != nil:
			t, rec, err := u.TOTP.use(in.Code, now)
			if err != nil {
				return err
			}
			nu.TOTP, byRecovery = t, rec
		case u.TOTPNew != "":
			step, ok := totpCheck(u.TOTPNew, cleanCode(in.Code), now, 0)
			if !ok {
				return errWrongCode
			}
			var hashes []string
			recovery, hashes = newRecovery()
			nu.TOTP, nu.TOTPNew, nu.TOTPDue = &TOTP{Secret: u.TOTPNew, Last: step, Recovery: hashes, Since: now.Unix()}, "", 0
		default:
			return errors.New("log in again")
		}
		st.Users[user] = &nu
		return nil
	})
	if err != nil {
		s.logAudit(auditEntry{User: user, Device: device(r), What: "Failed to log in", Error: "two-factor login: " + err.Error()})
		if err == errWrongCode {
			http.Error(w, "wrong code", http.StatusUnauthorized)
		} else {
			httpError(w, err)
		}
		return
	}
	s.logins.right(keys)
	l, err := s.session(w, r, user, "", remember && auto, func(st *State) error {
		if st.Users[user].Password != hash {
			return errors.New("the user just changed, try again")
		}
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	what := "Logged in with two-factor login"
	switch {
	case skipped:
		what = "Logged in, putting off setting up two-factor login"
	case byRecovery:
		what = "Logged in with a recovery code"
	case recovery != nil:
		what = "Logged in, setting up two-factor login"
	}
	if l.Expires == 0 {
		what += ", automatically from now on on this device"
	}
	if in.Trust && !skipped {
		_, secret := s.userSecrets(user)
		exp := now.Add(totpTrustDays * 24 * time.Hour)
		http.SetCookie(w, &http.Cookie{Name: trustCookie, Value: s.signed("2fa-trust", user, exp, hash, secret), Path: "/api/login",
			MaxAge: totpTrustDays * 24 * 3600, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: isHTTPS(r)})
		what += ", trusting this device for 30 days"
	}
	s.logAudit(auditEntry{User: user, Device: l.Device, What: what, OK: true})
	if recovery != nil {
		writeJSON(w, map[string]any{"recovery": recovery})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- the user's own settings

// person is the user a request to change their own two-factor login is from: a person logged in, not a program.
func (s *Server) person(w http.ResponseWriter, r *http.Request) string {
	if byKey(r) {
		http.Error(w, "set up two-factor login in the web app; an API token can't", http.StatusForbidden)
		return ""
	}
	name, _ := s.who(r)
	if name == "" {
		http.Error(w, "login required", http.StatusUnauthorized)
	}
	return name
}

// get2FA says whether the user has two-factor login on, how many recovery codes are left, and whether it's required.
func (s *Server) get2FA(w http.ResponseWriter, r *http.Request) {
	name, _ := s.who(r)
	if name == "" {
		http.Error(w, "login required", http.StatusUnauthorized)
		return
	}
	out := map[string]any{}
	s.st.view(func(st *State) {
		u := st.Users[name]
		if u == nil {
			return
		}
		out["enabled"], out["required"], out["password"] = u.TOTP != nil, requires2FA(st, u), u.Password != ""
		if u.TOTP != nil {
			out["since"], out["recoveryLeft"] = u.TOTP.Since, len(u.TOTP.Recovery)
		}
	})
	writeJSON(w, out)
}

// setup2FA starts setting two-factor login up: a new secret, which confirm2FA turns on with its first code.
func (s *Server) setup2FA(w http.ResponseWriter, r *http.Request) {
	name := s.person(w, r)
	if name == "" {
		return
	}
	secret := newTOTPSecret()
	err := s.st.update(func(st *State) error {
		u := st.Users[name]
		switch {
		case u == nil:
			return errNotFound
		case u.TOTP != nil:
			return errors.New("two-factor login is on already: turn it off first")
		case u.Password == "":
			return errors.New("you log in through single sign-on or a login proxy, without a password here: two-factor login is your provider's")
		}
		nu := *u
		nu.TOTPNew = secret
		st.Users[name] = &nu
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	writeJSON(w, s.setupInfo(name, secret))
}

// codeRequest checks a code under the login throttle and runs change with the user and their TOTP with the code
// used up. It answers the request when it fails.
func (s *Server) codeRequest(w http.ResponseWriter, r *http.Request, name, code string, change func(st *State, u *User, t *TOTP) error) bool {
	keys := loginKeys(name, s.clientAddr(r))
	now := time.Now()
	if wait := s.logins.try(now, keys); wait > 0 {
		tooMany(w, wait)
		return false
	}
	err := s.st.update(func(st *State) error {
		u := st.Users[name]
		if u == nil {
			return errNotFound
		}
		var t *TOTP
		var err error
		if u.TOTP != nil {
			t, _, err = u.TOTP.use(code, now)
		} else if step, ok := totpCheck(u.TOTPNew, cleanCode(code), now, 0); ok {
			t = &TOTP{Secret: u.TOTPNew, Last: step, Since: now.Unix()}
		} else if u.TOTPNew == "" {
			return errors.New("two-factor login isn't on")
		} else {
			err = errWrongCode
		}
		if err != nil {
			return err
		}
		return change(st, u, t)
	})
	switch {
	case err == errWrongCode:
		http.Error(w, "wrong code", http.StatusBadRequest)
	case err != nil:
		httpError(w, err)
	default:
		s.logins.right(keys)
		return true
	}
	return false
}

// confirm2FA turns two-factor login on with the new secret's first code, and gives the recovery codes, once.
func (s *Server) confirm2FA(w http.ResponseWriter, r *http.Request) {
	name := s.person(w, r)
	var in struct{ Code string }
	if name == "" || !readJSON(w, r, &in) {
		return
	}
	codes, hashes := newRecovery()
	if s.codeRequest(w, r, name, in.Code, func(st *State, u *User, t *TOTP) error {
		if u.TOTP != nil {
			return errors.New("two-factor login is on already")
		}
		nu := *u
		t.Recovery = hashes
		nu.TOTP, nu.TOTPNew, nu.TOTPDue = t, "", 0
		st.Users[name] = &nu
		return nil
	}) {
		writeJSON(w, map[string]any{"recovery": codes})
	}
}

// off2FA turns two-factor login off, with the password and a code; not while it's required.
func (s *Server) off2FA(w http.ResponseWriter, r *http.Request) {
	name := s.person(w, r)
	var in struct{ Password, Code string }
	if name == "" || !readJSON(w, r, &in) {
		return
	}
	hash, _ := s.userSecrets(name)
	keys := loginKeys(name, s.clientAddr(r))
	if wait := s.logins.try(time.Now(), keys); wait > 0 {
		tooMany(w, wait)
		return
	}
	if !slot(r) {
		return
	}
	ok := checkPassword(hash, in.Password)
	<-loginSlots
	if !ok {
		http.Error(w, "the password is wrong", http.StatusBadRequest)
		return
	}
	s.logins.right(keys)
	if s.codeRequest(w, r, name, in.Code, func(st *State, u *User, _ *TOTP) error {
		switch {
		case u.TOTP == nil:
			return errors.New("two-factor login isn't on")
		case u.Password != hash:
			return errors.New("the password just changed, try again")
		case requires2FA(st, u):
			return errors.New("two-factor login is required here: it can't be turned off")
		}
		nu := *u
		nu.TOTP, nu.TOTPNew = nil, ""
		st.Users[name] = &nu
		return nil
	}) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// recovery2FA replaces the recovery codes, with a code.
func (s *Server) recovery2FA(w http.ResponseWriter, r *http.Request) {
	name := s.person(w, r)
	var in struct{ Code string }
	if name == "" || !readJSON(w, r, &in) {
		return
	}
	codes, hashes := newRecovery()
	if s.codeRequest(w, r, name, in.Code, func(st *State, u *User, t *TOTP) error {
		if u.TOTP == nil {
			return errors.New("two-factor login isn't on")
		}
		nu := *u
		t.Recovery = hashes
		nu.TOTP = t
		st.Users[name] = &nu
		return nil
	}) {
		writeJSON(w, map[string]any{"recovery": codes})
	}
}

// reset2FA is an admin turning a user's two-factor login off, for a lost phone: they set it up again, at their next
// login if it's required.
func (s *Server) reset2FA(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	err := s.st.update(func(st *State) error {
		u := st.Users[name]
		if u == nil {
			return errNotFound
		}
		nu := *u
		nu.TOTP, nu.TOTPNew, nu.TOTPDue = nil, "", 0
		st.Users[name] = &nu
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
