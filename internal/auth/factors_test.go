//go:build linux || darwin

package auth

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"crypto"
)

const factorPassword = "synthetic-owner-password"

type factorTest struct {
	*testing.T
	a   *Authenticator
	dir string
	now time.Time
}

func newFactorTest(t *testing.T) *factorTest {
	t.Helper()
	f := &factorTest{T: t, dir: credentialTestDir(t), now: time.Unix(1_800_000_000, 0)}
	f.start()
	return f
}

// start is Brine started, again, on the same folder.
func (f *factorTest) start() {
	f.Helper()
	a, err := New(Config{User: "admin", Password: factorPassword})
	if err != nil {
		f.Fatal(err)
	}
	a.delay, a.now = 0, func() time.Time { return f.now }
	if err := a.EnableFactors(f.dir); err != nil {
		f.Fatal(err)
	}
	f.a = a
}

// send passes r through the middleware to the handlers that take part.
func (f *factorTest) send(r *http.Request) *http.Response {
	w := httptest.NewRecorder()
	f.a.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			f.a.HandleLogin(w, r)
		case factorSignInPath:
			f.a.HandleSignInFactor(w, r)
		case factorsPath:
			f.a.HandleFactors(w, r)
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	})).ServeHTTP(w, r)
	return w.Result()
}

func cookieOf(res *http.Response, name string) *http.Cookie {
	for _, c := range res.Cookies() {
		if c.Name == name && c.MaxAge >= 0 && c.Value != "" {
			return c
		}
	}
	return nil
}

func (f *factorTest) form(path, from string, fields url.Values, cookie *http.Cookie) *http.Response {
	r := httptest.NewRequest(http.MethodPost, "http://localhost:8080"+path, strings.NewReader(fields.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.RemoteAddr = from + ":1"
	if cookie != nil {
		r.AddCookie(cookie)
	}
	return f.send(r)
}

func (f *factorTest) password(from string) *http.Response {
	return f.form("/login", from, url.Values{"user": {"admin"}, "password": {factorPassword}, "next": {"/stacks"}}, nil)
}

// session signs in with the password alone.
func (f *factorTest) session() *http.Cookie {
	f.Helper()
	c := cookieOf(f.password("192.0.2.1"), SessionCookie)
	if c == nil {
		f.Fatal("no session")
	}
	return c
}

// waiting signs in as far as the second factor.
func (f *factorTest) waiting(from string) *http.Cookie {
	f.Helper()
	res := f.password(from)
	c := cookieOf(res, pendingCookie)
	if c == nil || cookieOf(res, SessionCookie) != nil || res.Header.Get("Location") != factorSignInPath {
		f.Fatal("the password alone did not lead to the second factor", res.StatusCode, res.Cookies())
	}
	return c
}

func (f *factorTest) change(session *http.Cookie, c FactorChange) (FactorResult, int, string) {
	f.Helper()
	body, _ := json.Marshal(c)
	r := httptest.NewRequest(http.MethodPost, "http://localhost:8080"+factorsPath, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(session)
	if sess := f.a.sessionFromRequest(r); sess != nil {
		r.Header.Set(csrfHeader, sess.csrf)
	}
	res := f.send(r)
	var out struct {
		FactorResult
		Error string
	}
	_ = json.NewDecoder(res.Body).Decode(&out)
	return out.FactorResult, res.StatusCode, out.Error
}

func (f *factorTest) must(session *http.Cookie, c FactorChange) FactorResult {
	f.Helper()
	out, status, text := f.change(session, c)
	if status != http.StatusOK {
		f.Fatal(c.Action, status, text)
	}
	return out
}

// codes adds one-time codes as the first factor. The clock moves on, so that
// the code used for it does not stand in the way of the next.
func (f *factorTest) codes(session *http.Cookie) (secret []byte, recovery []string) {
	f.Helper()
	begun := f.must(session, FactorChange{Action: AddCodes, Password: factorPassword})
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(begun.Secret)
	if err != nil || !strings.HasPrefix(begun.QR, "<svg") {
		f.Fatal("no secret to add")
	}
	done := f.must(session, FactorChange{Action: ProveFactor, Name: "Phone", Code: f.code(secret)})
	f.now = f.now.Add(time.Minute)
	return secret, done.Recovery
}

func (f *factorTest) code(secret []byte) string { return totpCode(secret, f.now.Unix()/totpPeriod) }

// passkey is an authenticator with one key.
type passkey struct {
	id  []byte
	key crypto.Signer
}

func newPasskey(t *testing.T, key crypto.Signer) passkey {
	t.Helper()
	id := make([]byte, 16)
	rand.Read(id)
	return passkey{id, key}
}

func (p passkey) public(t *testing.T) []byte {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(p.key.Public())
	if err != nil {
		t.Fatal(err)
	}
	return der
}

type signing struct {
	kind, origin, host string
	challenge          []byte
	flags              byte
	cross              bool
}

func (p passkey) sign(t *testing.T, s signing) *Assertion {
	t.Helper()
	client := fmt.Appendf(nil, `{"type":%q,"challenge":%q,"origin":%q,"crossOrigin":%v}`, s.kind, base64.RawURLEncoding.EncodeToString(s.challenge), s.origin, s.cross)
	host := sha256.Sum256([]byte(s.host))
	about := append(host[:], s.flags, 0, 0, 0, 0)
	hash := sha256.Sum256(client)
	digest := sha256.Sum256(append(bytes.Clone(about), hash[:]...))
	signature, err := p.key.Sign(rand.Reader, digest[:], crypto.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	return &Assertion{ID: p.id, ClientData: client, AuthenticatorData: about, Signature: signature}
}

func good(challenge []byte) signing {
	return signing{kind: "webauthn.get", origin: "http://localhost:8080", host: "localhost", challenge: challenge, flags: 1}
}

func ecKey(t *testing.T, curve elliptic.Curve) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestOneTimeCodesFollowTheStandard(t *testing.T) {
	t.Parallel()
	// RFC 6238, appendix B, cut to six digits.
	secret := []byte("12345678901234567890")
	for at, want := range map[int64]string{59: "287082", 1111111109: "081804", 1111111111: "050471", 1234567890: "005924", 2000000000: "279037", 20000000000: "353130"} {
		if got := totpCode(secret, at/totpPeriod); got != want {
			t.Errorf("at %d: %s, want %s", at, got, want)
		}
	}
	now := time.Unix(1_800_000_000, 0)
	step := now.Unix() / totpPeriod
	for off, want := range map[int64]bool{-2: false, -1: true, 0: true, 1: true, 2: false} {
		if _, ok := totpStep(secret, totpCode(secret, step+off), now, 0); ok != want {
			t.Errorf("%d steps away: %v", off, ok)
		}
	}
	if _, ok := totpStep(secret, totpCode(secret, step), now, step); ok {
		t.Error("a used code passed")
	}
}

func TestAPasskeyProvesOnlyWhatItSigned(t *testing.T) {
	t.Parallel()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	challenge := bytes.Repeat([]byte{7}, 32)
	addresses := []string{"localhost:8080", "brine.example.com"}
	for name, key := range map[string]crypto.Signer{"ES256": ecKey(t, elliptic.P256()), "RS256": rsaKey} {
		p := newPasskey(t, key)
		public := p.public(t)
		check := func(what string, s signing, want bool) {
			t.Helper()
			if got := p.sign(t, s).proves(public, "localhost", challenge, addresses); got != want {
				t.Errorf("%s, %s: %v", name, what, got)
			}
		}
		check("as it should be", good(challenge), true)
		for what, spoil := range map[string]func(*signing){
			"another challenge":    func(s *signing) { s.challenge = bytes.Repeat([]byte{8}, 32) },
			"no challenge":         func(s *signing) { s.challenge = nil },
			"a registration":       func(s *signing) { s.kind = "webauthn.create" },
			"another port":         func(s *signing) { s.origin = "http://localhost:9999" },
			"another site":         func(s *signing) { s.origin = "https://evil.example.com" },
			"another name":         func(s *signing) { s.origin = "https://brine.example.com" },
			"made for another":     func(s *signing) { s.host = "brine.example.com" },
			"nobody was there":     func(s *signing) { s.flags = 4 },
			"inside another page":  func(s *signing) { s.cross = true },
			"an origin that hides": func(s *signing) { s.origin = "ftp://localhost:8080" },
		} {
			s := good(challenge)
			spoil(&s)
			check(what, s, false)
		}
		other := newPasskey(t, ecKey(t, elliptic.P256()))
		if other.sign(t, good(challenge)).proves(public, "localhost", challenge, addresses) {
			t.Error("another key passed")
		}
		if p.sign(t, good(nil)).proves(public, "localhost", nil, addresses) {
			t.Error("an empty challenge passed")
		}
		plain := good(challenge)
		plain.origin, plain.host = "http://brine.example.com", "brine.example.com"
		if p.sign(t, plain).proves(public, "brine.example.com", challenge, addresses) {
			t.Error("plain HTTP passed")
		}
		plain.origin = "https://brine.example.com"
		if !p.sign(t, plain).proves(public, "brine.example.com", challenge, addresses) {
			t.Error("HTTPS did not pass")
		}
	}
	if passkeyKey(newPasskey(t, ecKey(t, elliptic.P384())).public(t)) != nil || passkeyKey([]byte("x")) != nil {
		t.Error("another kind of key was taken")
	}
}

func TestTheFirstFactorIsAddedProvedAndAskedFor(t *testing.T) {
	t.Parallel()
	f := newFactorTest(t)
	mine, other := f.session(), f.session()

	if _, status, _ := f.change(mine, FactorChange{Action: AddCodes, Password: "wrong"}); status != http.StatusForbidden {
		t.Fatal("begun without the password", status)
	}
	if _, status, _ := f.change(mine, FactorChange{Action: ProveFactor, Code: "123456"}); status != http.StatusConflict {
		t.Fatal("proved without a beginning", status)
	}
	f.must(mine, FactorChange{Action: AddCodes, Password: factorPassword})
	if _, status, _ := f.change(mine, FactorChange{Action: ProveFactor, Code: "000000"}); status != http.StatusForbidden || len(f.a.Factors().Factors) != 0 {
		t.Fatal("a factor counts without proof", status)
	}
	if f.session() == nil {
		t.Fatal("an unproved factor is asked for")
	}
	secret, recovery := f.codes(mine)
	if len(recovery) != recoveryCodeCount {
		t.Fatal("recovery codes:", len(recovery))
	}
	gone := httptest.NewRequest(http.MethodGet, "/", nil)
	gone.AddCookie(other)
	stays := httptest.NewRequest(http.MethodGet, "/", nil)
	stays.AddCookie(mine)
	if f.a.sessionFromRequest(gone) != nil || f.a.sessionFromRequest(stays) == nil {
		t.Fatal("the other session goes on, or this one ended")
	}

	// Nothing secret is in the clear but what one-time codes need.
	raw, err := os.ReadFile(filepath.Join(f.dir, factorsFile))
	info, statErr := os.Stat(filepath.Join(f.dir, factorsFile))
	if err != nil || statErr != nil || info.Mode().Perm() != 0600 || bytes.Contains(raw, []byte(recovery[0])) || bytes.Contains(raw, []byte(strings.ReplaceAll(recovery[0], "-", ""))) {
		t.Fatal("factors.json is not private", err, statErr)
	}

	f.start() // the factors outlast a restart
	code := f.code(secret)
	res := f.form(factorSignInPath, "192.0.2.1", url.Values{"code": {code[:3] + " " + code[3:]}}, f.waiting("192.0.2.1"))
	if cookieOf(res, SessionCookie) == nil || res.Header.Get("Location") != "/stacks" {
		t.Fatal("the code does not sign in", res.StatusCode)
	}
	f.start() // nor does a restart make a code good twice
	for name, value := range map[string]string{"a used code": code, "a wrong code": "000000", "nothing": "", "a wrong recovery code": "aaaa-aaaa-aaaa-aaaa"} {
		res := f.form(factorSignInPath, "192.0.2.1", url.Values{"code": {value}}, f.waiting("192.0.2.1"))
		if cookieOf(res, SessionCookie) != nil || res.StatusCode != http.StatusUnauthorized {
			t.Error(name, "signs in", res.StatusCode)
		}
	}
	for try, want := range []bool{true, false} {
		res := f.form(factorSignInPath, "192.0.2.1", url.Values{"code": {strings.ToUpper(recovery[3])}}, f.waiting("192.0.2.1"))
		if (cookieOf(res, SessionCookie) != nil) != want {
			t.Error("recovery code, use", try+1)
		}
	}
	if left := f.a.Factors().RecoveryLeft; left != recoveryCodeCount-1 {
		t.Error("recovery codes left:", left)
	}
}

func TestAPasskeyIsAddedAndSignsIn(t *testing.T) {
	t.Parallel()
	f := newFactorTest(t)
	mine := f.session()
	p := newPasskey(t, ecKey(t, elliptic.P256()))
	begun := f.must(mine, FactorChange{Action: AddPasskey, Password: factorPassword})
	if begun.Host != "localhost" || len(begun.Handle) == 0 {
		t.Fatal("begun as", begun)
	}
	if _, status, _ := f.change(mine, FactorChange{Action: ProveFactor, PublicKey: p.public(t), Passkey: p.sign(t, good([]byte("another")))}); status != http.StatusForbidden {
		t.Fatal("added without proof", status)
	}
	f.must(mine, FactorChange{Action: ProveFactor, PublicKey: p.public(t), Passkey: p.sign(t, good(begun.Challenge))})

	signIn := func(from string, answer func(challenge []byte) *Assertion) *http.Response {
		t.Helper()
		cookie := f.waiting(from)
		challenge := f.a.pending[sha256.Sum256([]byte(cookie.Value))].challenge
		text, _ := json.Marshal(answer(challenge))
		return f.form(factorSignInPath, from, url.Values{"passkey": {string(text)}}, cookie)
	}
	var kept *Assertion
	if res := signIn("192.0.2.1", func(c []byte) *Assertion { kept = p.sign(t, good(c)); return kept }); cookieOf(res, SessionCookie) == nil {
		t.Fatal("the passkey does not sign in", res.StatusCode)
	}
	if res := signIn("192.0.2.1", func([]byte) *Assertion { return kept }); cookieOf(res, SessionCookie) != nil {
		t.Fatal("an answer to an earlier sign-in signs in")
	}
	stranger := newPasskey(t, ecKey(t, elliptic.P256()))
	stranger.id = p.id
	if res := signIn("192.0.2.1", func(c []byte) *Assertion { return stranger.sign(t, good(c)) }); cookieOf(res, SessionCookie) != nil {
		t.Fatal("another key signs in")
	}

	// Confirming in Settings takes a challenge of its own, once.
	asked := f.must(mine, FactorChange{Action: AskPasskey})
	confirm := FactorChange{Action: NewRecovery, Passkey: p.sign(t, good(asked.Challenge))}
	if out := f.must(mine, confirm); len(out.Recovery) != recoveryCodeCount {
		t.Fatal("no new recovery codes")
	}
	if _, status, _ := f.change(mine, confirm); status != http.StatusForbidden {
		t.Fatal("the same answer confirmed twice", status)
	}
	asked = f.must(mine, FactorChange{Action: AskPasskey})
	f.now = f.now.Add(challengeLife)
	if _, status, _ := f.change(mine, FactorChange{Action: NewRecovery, Passkey: p.sign(t, good(asked.Challenge))}); status != http.StatusForbidden {
		t.Fatal("a late answer confirmed", status)
	}
}

func TestAPasskeyBelongsToThePublicAddress(t *testing.T) {
	t.Parallel()
	a := &Authenticator{}
	if err := a.SetPublicURL("https://Brine.example.com"); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/", nil)
	if got := a.passkeyHost(r); got != "brine.example.com" {
		t.Error("with a public address:", got)
	}
	if !a.secureCookies() {
		t.Error("cookies go over plain HTTP although the public address is https")
	}
	a.public = nil
	for host, want := range map[string]string{"127.0.0.1:8080": "", "[::1]:8080": "", "localhost:8080": "localhost", "Brine.lan": "brine.lan"} {
		r.Host = host
		if got := a.passkeyHost(r); got != want {
			t.Errorf("at %s: %q", host, got)
		}
	}
}

func TestChangesToTheFactorsAskForOne(t *testing.T) {
	t.Parallel()
	f := newFactorTest(t)
	mine := f.session()
	secret, recovery := f.codes(mine)
	id := f.a.Factors().Factors[0].ID
	changes := []FactorChange{{Action: RemoveFactor, ID: id}, {Action: NewRecovery}, {Action: RequireFactor}, {Action: OptionalFactor}, {Action: AddCodes}, {Action: AddPasskey}}
	for _, c := range changes {
		for name, proof := range map[string]FactorChange{"nothing": {}, "the password": {Password: factorPassword}, "a wrong recovery code": {Code: "aaaa-aaaa-aaaa-aaaa"}} {
			c.Password, c.Code = proof.Password, proof.Code
			if _, status, _ := f.change(mine, c); status != http.StatusForbidden {
				t.Errorf("%s with %s: %d", c.Action, name, status)
			}
			f.now = f.now.Add(attemptWindow / 10) // the session's own limit is not what is tested
		}
	}
	if state := f.a.Factors(); len(state.Factors) != 1 || state.Required || state.RecoveryLeft != recoveryCodeCount {
		t.Fatalf("changed without a factor: %+v", state)
	}
	f.must(mine, FactorChange{Action: RequireFactor, Code: f.code(secret)})
	if _, status, _ := f.change(mine, FactorChange{Action: RemoveFactor, ID: id, Code: recovery[0]}); status != http.StatusConflict || f.a.Factors().RecoveryLeft != recoveryCodeCount {
		t.Fatal("the last required factor", status)
	}
	f.must(mine, FactorChange{Action: OptionalFactor, Code: recovery[0]})
	f.must(mine, FactorChange{Action: RemoveFactor, ID: id, Code: recovery[1]})
	if state := f.a.Factors(); len(state.Factors) != 0 || state.RecoveryLeft != 0 {
		t.Fatalf("left behind: %+v", state)
	}
	f.session() // the password alone again
}

// Only a browser session of the local login changes the factors.
func TestOthersCannotChangeTheFactors(t *testing.T) {
	t.Parallel()
	f := newFactorTest(t)
	f.a.tokenHash = hashToken("owner-token")
	body := `{"action":"require","password":"` + factorPassword + `"}`
	post := func(prepare func(*http.Request)) int {
		r := httptest.NewRequest(http.MethodPost, factorsPath, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json")
		prepare(r)
		return f.send(r).StatusCode
	}
	as := func(person string, role Role) func(*http.Request) {
		id, sess, err := f.a.mintSession("someone", role)
		if err != nil {
			t.Fatal(err)
		}
		sess.person = person
		f.a.sessions[id] = sess
		return func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: SessionCookie, Value: id})
			r.Header.Set(csrfHeader, sess.csrf)
		}
	}
	mine := f.session()
	for name, tc := range map[string]struct {
		prepare func(*http.Request)
		want    int
	}{
		"nobody":                     {func(*http.Request) {}, http.StatusUnauthorized},
		"a session without CSRF":     {func(r *http.Request) { r.AddCookie(mine) }, http.StatusForbidden},
		"the API token":              {func(r *http.Request) { r.Header.Set("Authorization", "Bearer owner-token") }, http.StatusForbidden},
		"an owner from the provider": {as("sso:alice", RoleOwner), http.StatusForbidden},
		"a viewer":                   {as("sso:bob", RoleViewer), http.StatusForbidden},
	} {
		if got := post(tc.prepare); got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
	if f.a.Factors().Required {
		t.Fatal("changed")
	}
}

func TestTheLocalLoginMustHaveOne(t *testing.T) {
	t.Parallel()
	f := newFactorTest(t)
	mine := f.session()
	if out := f.must(mine, FactorChange{Action: RequireFactor, Password: factorPassword}); !out.SignedOut {
		t.Fatal("still signed in")
	}
	f.start()
	mine = f.session()
	get := func(path string) *http.Response {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.AddCookie(mine)
		return f.send(r)
	}
	if res := get("/stacks"); res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != factorsPath {
		t.Fatal("/stacks opens", res.StatusCode)
	}
	for _, path := range []string{"/api/stacks", factorsPath + "/", "//settings/second-factor", factorsPath + "/../../stacks"} {
		if res := get(path); res.StatusCode == http.StatusTeapot || res.StatusCode == http.StatusOK {
			t.Error(path, "opens", res.StatusCode)
		}
	}
	if res := get(factorsPath); res.StatusCode != http.StatusOK {
		t.Fatal("the page that adds one:", res.StatusCode)
	}
	if _, status, _ := f.change(mine, FactorChange{Action: OptionalFactor, Password: factorPassword}); status != http.StatusConflict {
		t.Fatal("the password alone turned it off", status)
	}
	f.codes(mine)
	if res := get("/stacks"); res.StatusCode != http.StatusTeapot {
		t.Fatal("still held back", res.StatusCode)
	}
}

func TestTriesAtTheFactorAreLimited(t *testing.T) {
	t.Parallel()
	f := newFactorTest(t)
	secret, recovery := f.codes(f.session())
	wrong := url.Values{"code": {"000000"}}

	// One sign-in has a few tries, then starts again.
	cookie := f.waiting("192.0.2.1")
	for try := 1; try <= pendingTries; try++ {
		f.form(factorSignInPath, "192.0.2.1", wrong, cookie)
	}
	if res := f.form(factorSignInPath, "192.0.2.1", url.Values{"code": {f.code(secret)}}, cookie); cookieOf(res, SessionCookie) != nil {
		t.Fatal("the sign-in outlived its tries")
	}
	// All of them together, from anywhere, have a few more.
	for try := pendingTries; try < maxWrongCodes; try++ {
		from := fmt.Sprintf("192.0.2.%d", 10+try)
		f.form(factorSignInPath, from, wrong, f.waiting(from))
	}
	res := f.form(factorSignInPath, "192.0.2.40", url.Values{"code": {f.code(secret)}}, f.waiting("192.0.2.40"))
	if cookieOf(res, SessionCookie) != nil || res.StatusCode != http.StatusTooManyRequests {
		t.Fatal("one-time codes can be guessed on", res.StatusCode)
	}
	// Which keeps the owner out neither now nor for good.
	if res := f.form(factorSignInPath, "192.0.2.41", url.Values{"code": {recovery[0]}}, f.waiting("192.0.2.41")); cookieOf(res, SessionCookie) == nil {
		t.Fatal("a recovery code is refused too")
	}
	f.now = f.now.Add(wrongCodeWindow)
	if res := f.form(factorSignInPath, "192.0.2.42", url.Values{"code": {f.code(secret)}}, f.waiting("192.0.2.42")); cookieOf(res, SessionCookie) == nil {
		t.Fatal("locked out for good")
	}
	// One address has a limit whatever it tries.
	var last int
	for range maxAttempts/pendingTries + 1 {
		cookie := f.waiting("192.0.2.50")
		for range pendingTries - 1 {
			last = f.form(factorSignInPath, "192.0.2.50", url.Values{"code": {"aaaa-aaaa-aaaa-aaaa"}}, cookie).StatusCode
		}
	}
	for range pendingTries - 1 {
		last = f.form(factorSignInPath, "192.0.2.50", url.Values{"code": {"aaaa-aaaa-aaaa-aaaa"}}, f.waiting("192.0.2.50")).StatusCode
	}
	if last != http.StatusTooManyRequests {
		t.Fatal("no limit for one address", last)
	}
}

func TestAPendingSignInEnds(t *testing.T) {
	t.Parallel()
	f := newFactorTest(t)
	secret, _ := f.codes(f.session())
	late := f.waiting("192.0.2.1")
	f.now = f.now.Add(pendingLife)
	res := f.form(factorSignInPath, "192.0.2.1", url.Values{"code": {f.code(secret)}}, late)
	if cookieOf(res, SessionCookie) != nil || res.Header.Get("Location") != "/login?again" {
		t.Fatal("a late factor signs in", res.StatusCode)
	}
	stale := f.waiting("192.0.2.1")
	f.a.login.revision++ // the sign-in was changed meanwhile
	if res := f.form(factorSignInPath, "192.0.2.1", url.Values{"code": {f.code(secret)}}, stale); cookieOf(res, SessionCookie) != nil {
		t.Fatal("an old password signs in")
	}
	for range maxPending + 5 {
		if _, _, err := f.a.signInLocal(f.a.login, "/"); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(f.a.pending); n > maxPending {
		t.Fatal("pending sign-ins:", n)
	}
}

// What a failed factor says to the audit log, which is never the code.
func TestAFailedFactorNamesItsKind(t *testing.T) {
	t.Parallel()
	f := newFactorTest(t)
	f.codes(f.session())
	cookie := f.waiting("192.0.2.1")
	for value, want := range map[string]string{"123321": "wrong one-time code", "abcd-abcd-abcd-abcd": "wrong recovery code"} {
		r := httptest.NewRequest(http.MethodPost, factorSignInPath, strings.NewReader("code="+value))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(cookie)
		ctx, sink := WithIdentitySink(context.Background())
		f.send(r.WithContext(ctx))
		if _, user := sink.Get(); sink.Reason() != want || user != "admin" {
			t.Errorf("%q by %q, want %q", sink.Reason(), user, want)
		}
	}
}

func TestUnreadableFactorsLetNobodyInByPassword(t *testing.T) {
	t.Parallel()
	f := newFactorTest(t)
	f.codes(f.session())
	path := filepath.Join(f.dir, factorsFile)
	if err := os.WriteFile(path, []byte(`{"factors":`), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := New(Config{User: "admin", Password: factorPassword})
	if err != nil {
		t.Fatal(err)
	}
	a.delay = 0
	if err := a.EnableFactors(f.dir); !errors.Is(err, ErrFactorsUnavailable) {
		t.Fatal("damage was not reported", err)
	}
	f.a = a
	// The answer does not depend on the password.
	right := f.password("192.0.2.1")
	wrong := f.form("/login", "192.0.2.1", url.Values{"user": {"admin"}, "password": {"wrong"}}, nil)
	if right.StatusCode != http.StatusServiceUnavailable || wrong.StatusCode != right.StatusCode || cookieOf(right, SessionCookie) != nil {
		t.Fatal(right.StatusCode, wrong.StatusCode)
	}

	found, required, err := RemoveStoredFactors(f.dir)
	if err != nil || !found || !required {
		t.Fatal("the way back in:", found, required, err)
	}
	f.start()
	if f.session() == nil || !f.a.Factors().Required {
		t.Fatal("not let in, or no longer asked to add one")
	}
}

// A folder that keeps no secrets has never kept factors, and goes on without.
func TestAFolderThatCannotKeepFactors(t *testing.T) {
	t.Parallel()
	f := newFactorTest(t)
	if err := os.Chmod(f.dir, 0755); err != nil {
		t.Fatal(err)
	}
	f.start()
	mine := f.session()
	if f.a.Factors().Kept {
		t.Fatal("kept in an open folder")
	}
	if _, status, _ := f.change(mine, FactorChange{Action: AddCodes, Password: factorPassword}); status != http.StatusServiceUnavailable {
		t.Fatal(status)
	}
}

func TestRemovingStoredFactorsKeepsTheRest(t *testing.T) {
	t.Parallel()
	f := newFactorTest(t)
	if found, _, err := RemoveStoredFactors(f.dir); found || err != nil {
		t.Fatal("removed what was not there", err)
	}
	_, recovery := f.codes(f.session())
	if found, required, err := RemoveStoredFactors(f.dir); !found || required || err != nil {
		t.Fatal(found, required, err)
	}
	// The Brine still running has what it had, and lets nobody in by it any more.
	if res := f.form(factorSignInPath, "192.0.2.1", url.Values{"code": {recovery[0]}}, f.waiting("192.0.2.1")); res.StatusCode != http.StatusServiceUnavailable || !f.a.Factors().Unreadable {
		t.Fatal("went on with a file changed under it", res.StatusCode)
	}
	if found, _, err := RemoveStoredFactors(f.dir); found || err != nil {
		t.Fatal("removed twice", err)
	}
	f.start()
	f.session()
}

func TestTheQRCodeMatchesAnotherEncoder(t *testing.T) {
	t.Parallel()
	want, err := os.ReadFile("testdata/qr.txt")
	if err != nil {
		t.Fatal(err)
	}
	dark, err := qrModules("otpauth://totp/Brine:admin?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&issuer=Brine")
	if err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	for _, row := range dark {
		for _, on := range row {
			got.WriteByte("01"[map[bool]int{true: 1}[on]])
		}
		got.WriteByte('\n')
	}
	if got.String() != string(want) {
		t.Errorf("got\n%s", got.String())
	}
	if _, err := qrModules(strings.Repeat("x", qrMaxText+1)); err == nil {
		t.Error("too much text was taken")
	}
	if uri := totpURI(make([]byte, totpBytes), strings.Repeat("ü", 64)); len(uri) > qrMaxText || !strings.Contains(uri, "secret=") {
		t.Error("a long name:", uri)
	}
}
