package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-jose/go-jose/v4"
	"github.com/umayr/brine/internal/auth/oidctest"
)

const (
	testClient = oidctest.ClientID
	testSecret = oidctest.ClientSecret
)

type ssoRig struct {
	t        *testing.T
	a        *Authenticator
	p        *oidctest.Provider
	router   *chi.Mux
	dir      string
	password string
	owner    string
	log      *syncBuffer
	// seen receives the request of each handled page.
	handle func(http.ResponseWriter, *http.Request)
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func secretFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(credentialTestDir(t), "client-secret")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

// newSSORig is Brine with a provider whose groups give roles, unless without.
func newSSORig(t *testing.T, edit ...func(*OIDCConfig)) *ssoRig {
	t.Helper()
	p := oidctest.New(t)
	dir := filepath.Join(credentialTestDir(t), "data")
	a, creds, _, err := NewWithCredentials(Config{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.EnablePeople(dir); err != nil {
		t.Fatal(err)
	}
	cfg := OIDCConfig{PublicURL: "http://127.0.0.1:8080", Issuer: p.URL, ClientID: testClient, ClientSecretFile: secretFile(t, testSecret+"\n", 0600),
		OwnerGroup: "owners", DeployerGroup: "deployers", ViewerGroup: "viewers"}
	for _, e := range edit {
		e(&cfg)
	}
	if err := a.EnableOIDC(cfg); err != nil {
		t.Fatal(err)
	}
	a.delay = 0
	rig := &ssoRig{t: t, a: a, p: p, dir: dir, password: creds.Password, owner: creds.User, log: &syncBuffer{}}
	rig.router = chi.NewRouter()
	rig.router.Use(a.Middleware)
	a.SetRoutes(rig.router)
	rig.router.HandleFunc("/login", a.HandleLogin)
	rig.router.Post("/logout", a.HandleLogout)
	rig.router.Get(ssoStartPath, a.HandleSSOStart)
	rig.router.Get(ssoCallbackPath, a.HandleSSOCallback)
	page := func(w http.ResponseWriter, r *http.Request) {
		if rig.handle != nil {
			rig.handle(w, r)
		}
	}
	rig.router.Get("/", page)
	rig.router.Get("/settings/general", page)
	rig.router.Get("/settings/tokens", page)
	rig.router.Post("/settings/tokens", page)
	rig.router.Post("/settings/people/{action}", page)
	old := log.Writer()
	log.SetOutput(rig.log)
	t.Cleanup(func() { log.SetOutput(old) })
	return rig
}

// browser keeps one browser's cookies.
type browser struct {
	rig     *ssoRig
	cookies map[string]string
	ip      string
}

func (rig *ssoRig) browser() *browser {
	return &browser{rig: rig, cookies: map[string]string{}, ip: "192.0.2.10"}
}

func (b *browser) do(r *http.Request) *httptest.ResponseRecorder {
	r.RemoteAddr = b.ip + ":1234"
	for name, value := range b.cookies {
		r.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	w := httptest.NewRecorder()
	b.rig.router.ServeHTTP(w, r)
	for _, c := range w.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(b.cookies, c.Name)
		} else {
			b.cookies[c.Name] = c.Value
		}
	}
	return w
}

func (b *browser) get(path string) *httptest.ResponseRecorder {
	return b.do(httptest.NewRequest(http.MethodGet, path, nil))
}

// begin starts a sign-in and returns what the provider would send back.
func (b *browser) begin(next string) url.Values {
	b.rig.t.Helper()
	path := ssoStartPath
	if next != "" {
		path += "?next=" + url.QueryEscape(next)
	}
	w := b.get(path)
	if w.Code != http.StatusSeeOther {
		b.rig.t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	return b.rig.p.Authorize(w.Header().Get("Location"))
}

func (b *browser) finish(answer url.Values) *httptest.ResponseRecorder {
	return b.get(ssoCallbackPath + "?" + answer.Encode())
}

func (b *browser) signIn() *httptest.ResponseRecorder { return b.finish(b.begin("")) }

func (b *browser) signedIn() bool { return b.get("/").Code == http.StatusOK }

// run runs do as the handler of a request from this browser, with its CSRF
// token on a change.
func (b *browser) run(method, path string, do func(*http.Request)) int {
	b.rig.t.Helper()
	var csrf string
	b.rig.handle = func(_ http.ResponseWriter, r *http.Request) { csrf = b.rig.a.CSRFFor(r) }
	b.get("/")
	b.rig.handle = func(_ http.ResponseWriter, r *http.Request) {
		if do != nil {
			do(r)
		}
	}
	defer func() { b.rig.handle = nil }()
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("Accept", "application/json")
	r.Header.Set("X-CSRF-Token", csrf)
	return b.do(r).Code
}

// refused checks that the callback's answer let nobody in, said the one
// sentence, and logged why without anything secret.
func (rig *ssoRig) refused(b *browser, w *httptest.ResponseRecorder, reason string) {
	rig.t.Helper()
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login?sso=failed" {
		rig.t.Fatalf("answered %d %s %q, want the failure", w.Code, w.Header().Get("Location"), rig.log.String())
	}
	if b.cookies[SessionCookie] != "" || b.cookies[flowCookie] != "" {
		rig.t.Fatal("a cookie was left:", b.cookies)
	}
	logged := rig.log.String()
	if !strings.Contains(logged, reason) {
		rig.t.Fatalf("log %q, want %q", logged, reason)
	}
	page := b.get("/login?sso=failed").Body.String()
	if !strings.Contains(page, "Sign-in with the provider did not work. Brine&#39;s log says why.") || strings.Contains(page, reason) {
		rig.t.Fatal("the page says something else:", page)
	}
	rig.p.Mu.Lock()
	defer rig.p.Mu.Unlock()
	for _, secret := range rig.p.Secrets {
		if secret != "" && (strings.Contains(logged, secret) || strings.Contains(page, secret)) {
			rig.t.Fatalf("a secret reached the log or page: %q", logged)
		}
	}
}

func TestSignInThroughProvider(t *testing.T) {
	rig := newSSORig(t)
	b := rig.browser()
	answer := b.begin("/settings/tokens?x=1")
	w := b.finish(answer)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/settings/tokens?x=1" || b.cookies[SessionCookie] == "" {
		t.Fatalf("sign-in: %d %s %s", w.Code, w.Header().Get("Location"), rig.log.String())
	}
	var user, person string
	var role Role
	b.run(http.MethodGet, "/", func(r *http.Request) { user, person, role = rig.a.User(r), rig.a.Person(r), RoleOf(r) })
	if user != "sso:alice" || person != "sso:alice" || role != RoleOwner {
		t.Fatal("signed in as", user, person, role)
	}

	// Signing in again gives a new session and ends the old one.
	first := b.cookies[SessionCookie]
	b.signIn()
	if b.cookies[SessionCookie] == first {
		t.Fatal("the session kept its ID")
	}
	old := rig.browser()
	old.cookies[SessionCookie] = first
	if old.signedIn() {
		t.Fatal("the earlier session still works")
	}

	// Signing out says the provider may not have.
	var csrf string
	rig.handle = func(_ http.ResponseWriter, r *http.Request) { csrf = rig.a.CSRFFor(r) }
	b.get("/")
	r := httptest.NewRequest(http.MethodPost, "/logout", nil)
	r.Header.Set("X-CSRF-Token", csrf)
	if to := b.do(r).Header().Get("Location"); to != "/login?sso=out" {
		t.Fatal("sign-out went to", to)
	}
	if page := b.get("/login?sso=out").Body.String(); !strings.Contains(page, "may still be signed in at the provider") {
		t.Fatal(page)
	}
}

func TestSignInReturnsToLocalPathsOnly(t *testing.T) {
	rig := newSSORig(t)
	for _, next := range []string{"https://elsewhere.example/", "//elsewhere.example/", `/\elsewhere.example`, "/\t/elsewhere.example", "javascript:alert(1)", "elsewhere", "/" + strings.Repeat("a", maxNext)} {
		b := rig.browser()
		if to := b.finish(b.begin(next)).Header().Get("Location"); to != "/" {
			t.Fatalf("next %q led to %q", next, to)
		}
	}
}

// Each of these makes one thing wrong in an answer that is otherwise good.
func TestCallbackRefuses(t *testing.T) {
	cases := map[string]struct {
		reason string
		// wrong changes the provider before the sign-in starts.
		wrong func(rig *ssoRig)
		// answer changes what comes back to Brine, or the browser.
		answer func(rig *ssoRig, b *browser, q url.Values)
	}{
		"state":          {reason: "state does not match", answer: func(_ *ssoRig, _ *browser, q url.Values) { q.Set("state", "x"+q.Get("state")) }},
		"no state":       {reason: "state does not match", answer: func(_ *ssoRig, _ *browser, q url.Values) { q.Del("state") }},
		"cookie missing": {reason: "no sign-in was waiting", answer: func(_ *ssoRig, b *browser, _ url.Values) { delete(b.cookies, flowCookie) }},
		"cookie of another browser": {reason: "state does not match", answer: func(rig *ssoRig, b *browser, _ url.Values) {
			other := rig.browser()
			other.begin("")
			b.cookies[flowCookie] = other.cookies[flowCookie]
		}},
		"expired": {reason: "took too long", answer: func(rig *ssoRig, _ *browser, _ url.Values) {
			rig.a.now = func() time.Time { return time.Now().Add(flowLife + time.Second) }
		}},
		"nonce": {reason: "nonce does not match", wrong: func(rig *ssoRig) {
			rig.p.Claims = func(c map[string]any) { c["nonce"] = "another" }
		}},
		"PKCE": {reason: "did not exchange the code: invalid_grant", answer: func(rig *ssoRig, _ *browser, q url.Values) {
			rig.p.Mu.Lock()
			defer rig.p.Mu.Unlock()
			rig.p.Codes[q.Get("code")].Set("code_challenge", "of-another-verifier")
		}},
		"issuer in the token": {reason: "different provider", wrong: func(rig *ssoRig) {
			rig.p.Claims = func(c map[string]any) { c["iss"] = "https://elsewhere.example" }
		}},
		"issuer in the answer": {reason: "names another issuer", answer: func(_ *ssoRig, _ *browser, q url.Values) { q.Set("iss", "https://elsewhere.example") }},
		"audience": {reason: "expected audience", wrong: func(rig *ssoRig) {
			rig.p.Claims = func(c map[string]any) { c["aud"] = "another" }
		}},
		"several audiences, no azp": {reason: "authorized party", wrong: func(rig *ssoRig) {
			rig.p.Claims = func(c map[string]any) { c["aud"] = []string{testClient, "another"} }
		}},
		"several audiences, another azp": {reason: "authorized party", wrong: func(rig *ssoRig) {
			rig.p.Claims = func(c map[string]any) { c["aud"], c["azp"] = []string{testClient, "another"}, "another" }
		}},
		"azp": {reason: "authorized party", wrong: func(rig *ssoRig) {
			rig.p.Claims = func(c map[string]any) { c["azp"] = "another" }
		}},
		"ended": {reason: "expired", wrong: func(rig *ssoRig) {
			rig.p.Claims = func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() }
		}},
		"algorithm none": {reason: "ID token refused", wrong: func(rig *ssoRig) {
			rig.p.Sign = func(payload []byte) string {
				return base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","kid":"k1"}`)) + "." + base64.RawURLEncoding.EncodeToString(payload) + "."
			}
		}},
		"HS256 with the public key": {reason: "ID token refused", wrong: func(rig *ssoRig) {
			public, err := x509.MarshalPKIXPublicKey(&rig.p.Key.PublicKey)
			if err != nil {
				rig.t.Fatal(err)
			}
			rig.p.Sign = func(payload []byte) string {
				signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: public}, (&jose.SignerOptions{}).WithHeader("kid", "k1"))
				if err != nil {
					rig.t.Error(err)
					return ""
				}
				object, _ := signer.Sign(payload)
				text, _ := object.CompactSerialize()
				return text
			}
		}},
		"signed by another key": {reason: "failed to verify signature", wrong: func(rig *ssoRig) {
			other, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				rig.t.Fatal(err)
			}
			rig.p.Sign = func(payload []byte) string { return rig.p.Signed(other, "k1", payload) }
		}},
		"unknown key with the provider down": {reason: "failed to verify signature", wrong: func(rig *ssoRig) {
			if w := rig.browser().signIn(); w.Header().Get("Location") != "/" {
				rig.t.Fatal("the first sign-in failed")
			}
			other, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				rig.t.Fatal(err)
			}
			rig.p.KeysDown = true
			rig.p.Sign = func(payload []byte) string { return rig.p.Signed(other, "k2", payload) }
		}},
		"UserInfo of another subject": {reason: "UserInfo is about another subject", wrong: func(rig *ssoRig) { rig.p.UserInfo["sub"] = "u-2" }},
		"the provider's error": {reason: "the provider answered access_denied", answer: func(_ *ssoRig, _ *browser, q url.Values) {
			q.Del("code")
			q.Set("error", "access_denied")
			q.Set("error_description", "<script>")
		}},
		"no groups claim":      {reason: "no groups claim", wrong: func(rig *ssoRig) { delete(rig.p.UserInfo, "groups") }},
		"groups as one name":   {reason: "not a list of names", wrong: func(rig *ssoRig) { rig.p.UserInfo["groups"] = "owners" }},
		"groups with a number": {reason: "not a list of names", wrong: func(rig *ssoRig) { rig.p.UserInfo["groups"] = []any{"owners", 1} }},
		"groups null":          {reason: "not a list of names", wrong: func(rig *ssoRig) { rig.p.UserInfo["groups"] = nil }},
		"groups oddly typed in the ID token": {reason: "not a list of names", wrong: func(rig *ssoRig) {
			rig.p.Claims = func(c map[string]any) { c["groups"] = map[string]any{"owners": true} }
		}},
		"no code": {reason: "sent no code", answer: func(_ *ssoRig, _ *browser, q url.Values) { q.Del("code") }},
		"an answer too large": {reason: "did not exchange the code", wrong: func(rig *ssoRig) {
			rig.p.TokenBody = func(w http.ResponseWriter, _ *http.Request) bool {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"access_token":"`+strings.Repeat("a", maxProviderBytes)+`"}`)
				return true
			}
		}},
		"a redirect to another host": {reason: "did not exchange the code", wrong: func(rig *ssoRig) {
			elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { rig.t.Error("the redirect was followed") }))
			rig.t.Cleanup(elsewhere.Close)
			rig.p.TokenBody = func(w http.ResponseWriter, r *http.Request) bool {
				http.Redirect(w, r, elsewhere.URL+"/token", http.StatusTemporaryRedirect)
				return true
			}
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			rig := newSSORig(t)
			if c.wrong != nil {
				c.wrong(rig)
			}
			b := rig.browser()
			q := b.begin("")
			if c.answer != nil {
				c.answer(rig, b, q)
			}
			rig.refused(b, b.finish(q), c.reason)
		})
	}
}

// Someone the provider vouches for is told that a group is missing, not that
// something broke.
func TestSignInWithoutAGroupSaysSo(t *testing.T) {
	rig := newSSORig(t)
	rig.p.UserInfo["groups"] = []string{"Owners", "staff"}
	b := rig.browser()
	w := b.finish(b.begin(""))
	if w.Header().Get("Location") != "/login?sso=nogroup" || b.cookies[SessionCookie] != "" {
		t.Fatalf("answered %q %v", w.Header().Get("Location"), b.cookies)
	}
	if !strings.Contains(rig.log.String(), "no matching group") {
		t.Fatal(rig.log.String())
	}
	if page := b.get("/login?sso=nogroup").Body.String(); !strings.Contains(page, "in no group that may use Brine") {
		t.Fatal(page)
	}
}

func TestCallbackCookieIsUsedOnce(t *testing.T) {
	rig := newSSORig(t)
	b := rig.browser()
	q := b.begin("")
	cookie := b.cookies[flowCookie]
	if w := b.finish(q); w.Header().Get("Location") != "/" {
		t.Fatal(rig.log.String())
	}
	again := rig.browser()
	again.cookies[flowCookie] = cookie
	rig.refused(again, again.finish(q), "no sign-in was waiting")
}

// What the test above changes one at a time is good when nothing is changed.
func TestCallbackAccepts(t *testing.T) {
	for name, change := range map[string]func(*ssoRig){
		"as it is": func(*ssoRig) {},
		"several audiences with this client as azp": func(rig *ssoRig) {
			rig.p.Claims = func(c map[string]any) { c["aud"], c["azp"] = []string{testClient, "another"}, testClient }
		},
		"groups in the ID token": func(rig *ssoRig) {
			delete(rig.p.UserInfo, "groups")
			rig.p.Claims = func(c map[string]any) { c["groups"] = []string{"viewers"} }
		},
		"a rotated key": func(rig *ssoRig) {
			rig.browser().signIn()
			other, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				rig.t.Fatal(err)
			}
			rig.p.Key, rig.p.KID = other, "k2"
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newSSORig(t)
			change(rig)
			b := rig.browser()
			if w := b.signIn(); w.Header().Get("Location") != "/" || !b.signedIn() {
				t.Fatal(w.Header().Get("Location"), rig.log.String())
			}
		})
	}
}

func TestSignInLimits(t *testing.T) {
	rig := newSSORig(t)
	b := rig.browser()
	// Callbacks nobody waits for are counted, and stop being logged.
	codes := map[int]int{}
	for range maxAttempts + 5 {
		codes[b.get(ssoCallbackPath+"?code=x&state=y").Code]++
	}
	if codes[http.StatusSeeOther] != maxAttempts || codes[http.StatusTooManyRequests] != 5 {
		t.Fatal(codes)
	}
	if got := strings.Count(rig.log.String(), "refused"); got != maxAttempts {
		t.Fatal("logged", got)
	}
	// The same budget holds starts, and the password keeps its own.
	if code := b.get(ssoStartPath).Code; code != http.StatusTooManyRequests {
		t.Fatal("start:", code)
	}
	r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{"user": {rig.owner}, "password": {rig.password}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if w := b.do(r); w.Code != http.StatusSeeOther {
		t.Fatal("the password sign-in was limited too:", w.Code)
	}
	// Sign-ins under way are bounded; the oldest makes room.
	p := rig.a.oidc
	for i := range maxFlows + 50 {
		p.keep(strings.Repeat("c", 1+i%7)+string(rune(i)), &flow{})
	}
	if len(p.flows) > maxFlows || p.order.Len() != len(p.flows) {
		t.Fatal("kept", len(p.flows), p.order.Len())
	}
}

func TestProviderThatCannotBeReached(t *testing.T) {
	rig := newSSORig(t)
	rig.p.Close()
	b := rig.browser()
	if to := b.get(ssoStartPath).Header().Get("Location"); to != "/login?sso=unreachable" {
		t.Fatal(to)
	}
	page := b.get("/login?sso=unreachable").Body.String()
	if !strings.Contains(page, "cannot be reached") || !strings.Contains(page, `action="/login"`) {
		t.Fatal(page)
	}
}

func TestWithoutAProviderNothingAnswers(t *testing.T) {
	t.Parallel()
	a, err := New(Config{User: "admin", Password: "synthetic-password"})
	if err != nil {
		t.Fatal(err)
	}
	handler := a.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("reached") }))
	for _, path := range []string{ssoStartPath, ssoCallbackPath} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/login?") {
			t.Fatal(path, w.Code)
		}
	}
	for _, path := range []string{"/login", "/login?sso=failed", "/login?sso=waiting"} {
		w := httptest.NewRecorder()
		a.HandleLogin(w, httptest.NewRequest(http.MethodGet, path, nil))
		if body := w.Body.String(); strings.Contains(body, "SSO") || strings.Contains(body, ssoStartPath) || strings.Contains(body, "provider") {
			t.Fatal("the sign-in page changed:", body)
		}
	}
}

func TestProviderSettings(t *testing.T) {
	t.Parallel()
	good := OIDCConfig{PublicURL: "https://brine.example", Issuer: "https://auth.example", ClientID: "brine", ClientSecretFile: secretFile(t, "s3cret-value\n", 0400)}
	enable := func(c OIDCConfig) error {
		a, err := New(Config{User: "admin", Password: "synthetic-password"})
		if err != nil {
			t.Fatal(err)
		}
		return a.EnableOIDC(c)
	}
	if err := enable(good); err != nil {
		t.Fatal(err)
	}
	if !(OIDCConfig{Issuer: "x"}).Set() || (OIDCConfig{PublicURL: "https://brine.example"}).Set() {
		t.Fatal("Set")
	}
	link := filepath.Join(credentialTestDir(t), "link")
	if err := os.Symlink(good.ClientSecretFile, link); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*OIDCConfig){
		"no public address":   func(c *OIDCConfig) { c.PublicURL = "" },
		"no issuer":           func(c *OIDCConfig) { c.Issuer = "" },
		"no client":           func(c *OIDCConfig) { c.ClientID = "" },
		"no secret":           func(c *OIDCConfig) { c.ClientSecretFile = "" },
		"http issuer":         func(c *OIDCConfig) { c.Issuer = "http://auth.example" },
		"http public address": func(c *OIDCConfig) { c.PublicURL = "http://192.168.1.5:8080" },
		"public path":         func(c *OIDCConfig) { c.PublicURL = "https://brine.example/brine" },
		"issuer query":        func(c *OIDCConfig) { c.Issuer += "?x=1" },
		"issuer with a user":  func(c *OIDCConfig) { c.Issuer = "https://a:b@auth.example" },
		"secret others read":  func(c *OIDCConfig) { c.ClientSecretFile = secretFile(t, "s3cret-value", 0644) },
		"secret link":         func(c *OIDCConfig) { c.ClientSecretFile = link },
		"secret empty":        func(c *OIDCConfig) { c.ClientSecretFile = secretFile(t, "\n", 0600) },
		"secret of two lines": func(c *OIDCConfig) { c.ClientSecretFile = secretFile(t, "s3cret-value\nmore", 0600) },
		"secret folder":       func(c *OIDCConfig) { c.ClientSecretFile = credentialTestDir(t) },
	} {
		c := good
		change(&c)
		if err := enable(c); err == nil {
			t.Error(name, "was accepted")
		} else if strings.Contains(err.Error(), "s3cret-value") {
			t.Error(name, "shows the secret:", err)
		}
	}
	off, err := New(Config{NoAuth: true})
	if err != nil || off.EnableOIDC(good) == nil {
		t.Fatal("accepted without authentication")
	}
}

func TestProviderNamesCannotPassForOthers(t *testing.T) {
	rig := newSSORig(t)
	people := func(sub, preferred, name string) string {
		t.Helper()
		rig.p.Claims = func(c map[string]any) { c["sub"] = sub }
		rig.p.UserInfo = map[string]any{"sub": sub, "preferred_username": preferred, "name": name, "groups": []string{"viewers"}}
		b := rig.browser()
		b.ip = "192.0.2." + sub
		b.signIn()
		var user string
		b.run(http.MethodGet, "/", func(r *http.Request) { user = rig.a.User(r) })
		return user
	}
	got := []string{
		people("1", "admin", "admin"),
		people("2", "token:deploy", "x"),
		people("3", "Admin", "\u202enimda\n<b>"),
		people("4", strings.Repeat("é", 100)+strings.Repeat("a", 100), strings.Repeat("n", 500)),
		people("5", "", ""),
	}
	want := []string{"sso:admin", "sso:token-deploy", "sso:admin-2", "sso:" + strings.Repeat("a", maxHandle), "sso:user"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("person %d is %q, want %q", i+1, got[i], want[i])
		}
	}
	listed, err := rig.a.People()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range listed {
		if len([]rune(p.Name)) > maxNameRunes || strings.ContainsAny(p.Name, "\n\u202e") {
			t.Errorf("name %q", p.Name)
		}
	}
	// A new name at the provider does not make a new person, nor a new handle.
	if again := people("1", "bob", "Bob"); again != "sso:admin" {
		t.Fatal("the same subject became", again)
	}
}

// openRead holds a read open as b or with a token, and reports when it ends.
func (rig *ssoRig) openRead(serve func(do func(*http.Request))) <-chan error {
	rig.t.Helper()
	started, ended := make(chan struct{}), make(chan error, 1)
	go func() {
		serve(func(r *http.Request) {
			close(started)
			select {
			case <-r.Context().Done():
				ended <- r.Context().Err()
			case <-time.After(10 * time.Second):
				ended <- errors.New("still open")
			}
		})
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		rig.t.Fatal("the read did not open")
	}
	return ended
}

func (rig *ssoRig) bearer(token string, do func(*http.Request)) int {
	rig.handle = func(_ http.ResponseWriter, r *http.Request) {
		if do != nil {
			do(r)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	return rig.browser().do(r).Code
}

func (rig *ssoRig) token(b *browser, password, name string, role Role) (secret string, err error) {
	rig.t.Helper()
	b.run(http.MethodPost, "/settings/tokens", func(r *http.Request) {
		secret, err = rig.a.CreateToken(r, password, name, role, time.Hour)
	})
	return secret, err
}

// held is everything one person can have open.
type held struct {
	b       *browser
	token   string
	stream  <-chan error
	tokened <-chan error
	console context.Context
	ticket  context.Context
}

// bob signs in as a deployer and opens one of each.
func (rig *ssoRig) bob() held {
	rig.t.Helper()
	rig.p.Claims = func(c map[string]any) { c["sub"] = "u-bob" }
	rig.p.UserInfo = map[string]any{"sub": "u-bob", "preferred_username": "bob", "groups": []string{"deployers"}}
	b := rig.browser()
	b.ip = "192.0.2.20"
	if w := b.signIn(); w.Header().Get("Location") != "/" && w.Header().Get("Location") != "/login?sso=waiting" {
		rig.t.Fatal(w.Header().Get("Location"), rig.log.String())
	}
	h := held{b: b}
	return h
}

func (rig *ssoRig) open(h *held) {
	rig.t.Helper()
	var err error
	if h.token, err = rig.token(h.b, "", "bob-script", RoleDeployer); err != nil {
		rig.t.Fatal(err)
	}
	h.b.run(http.MethodGet, "/", func(r *http.Request) {
		live, _, ok := rig.a.SessionContext(r)
		if !ok {
			rig.t.Error("no session context")
			return
		}
		// What a console lives by outlasts the request that asked for it here.
		h.console, h.ticket = context.WithoutCancel(live), rig.a.SessionLife(r)
	})
	// Read the cookie and token before the handler is swapped by another read.
	h.stream = rig.openRead(func(do func(*http.Request)) {
		rig.handle = func(_ http.ResponseWriter, r *http.Request) { do(r) }
		h.b.get("/")
	})
	h.tokened = rig.openRead(func(do func(*http.Request)) { rig.bearer(h.token, do) })
	rig.handle = nil
}

func (rig *ssoRig) closed(h held) {
	rig.t.Helper()
	for name, ended := range map[string]<-chan error{"session stream": h.stream, "token stream": h.tokened} {
		if err := <-ended; !errors.Is(err, context.Canceled) {
			rig.t.Error(name, "was left open:", err)
		}
	}
	if h.ticket.Err() == nil {
		rig.t.Error("the console's session is still live")
	}
	if h.b.signedIn() {
		rig.t.Error("the session still works")
	}
}

func (rig *ssoRig) change(owner *browser, action PersonAction, role Role, password string) error {
	rig.t.Helper()
	err := errors.New("not run")
	owner.run(http.MethodPost, "/settings/people/x", func(r *http.Request) {
		r.PostForm = url.Values{"subject": {"u-bob"}}
		err = rig.a.ChangePerson(r, "sso:bob", action, role, password)
	})
	return err
}

func TestDisablingAPersonStopsWhatTheyHaveOpen(t *testing.T) {
	rig := newSSORig(t)
	owner := rig.browser()
	owner.signIn()
	h := rig.bob()
	rig.open(&h)
	if code := h.b.run(http.MethodPost, "/settings/people/disable", nil); code != http.StatusForbidden {
		t.Fatal("a deployer reached People:", code)
	}
	if err := rig.change(owner, DisablePerson, 0, ""); err != nil {
		t.Fatal(err)
	}
	rig.closed(h)
	if code := rig.bearer(h.token, nil); code != http.StatusUnauthorized {
		t.Fatal("the token of a disabled person:", code)
	}
	again := rig.browser()
	again.ip = "192.0.2.21"
	rig.refused(again, again.signIn(), "disabled")
	if !owner.signedIn() {
		t.Fatal("someone else was signed out")
	}
	if err := rig.change(owner, EnablePerson, 0, ""); err != nil {
		t.Fatal(err)
	}
	if code := rig.bearer(h.token, nil); code != http.StatusOK {
		t.Fatal("the token after enabling:", code)
	}
}

// A lower group at the provider takes effect at the person's next sign-in, on
// everything they had.
func TestLoweringGroupsStopsWhatAPersonHasOpen(t *testing.T) {
	for name, groups := range map[string][]string{"lower": {"viewers"}, "gone": {"staff"}} {
		t.Run(name, func(t *testing.T) {
			rig := newSSORig(t)
			h := rig.bob()
			rig.open(&h)
			rig.p.UserInfo["groups"] = groups
			next := rig.browser()
			next.ip = "192.0.2.22"
			next.signIn()
			rig.closed(h)
			var role Role
			code := rig.bearer(h.token, func(r *http.Request) { role = RoleOf(r) })
			if name == "lower" && (code != http.StatusOK || role != RoleViewer) {
				t.Fatal("the token of a lowered person:", code, role)
			}
			if name == "gone" && (code != http.StatusUnauthorized || next.signedIn()) {
				t.Fatal("someone in no group:", code)
			}
		})
	}
}

// Without group flags a person waits, and the owner gives and lowers roles.
func TestRolesGivenByTheOwner(t *testing.T) {
	rig := newSSORig(t, func(c *OIDCConfig) { c.OwnerGroup, c.DeployerGroup, c.ViewerGroup = "", "", "" })
	rig.p.UserInfo["groups"] = []string{"owners"}
	owner := rig.browser()
	owner.cookies = map[string]string{}
	r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{"user": {rig.owner}, "password": {rig.password}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	owner.do(r)

	h := rig.bob()
	if h.b.cookies[SessionCookie] != "" {
		t.Fatal("a waiting person has a session")
	}
	if page := h.b.get("/login?sso=waiting").Body.String(); !strings.Contains(page, "An owner has to give you a role") {
		t.Fatal(page)
	}
	if err := rig.change(owner, GiveRole, RoleDeployer, ""); err != nil {
		t.Fatal(err)
	}
	h.b.signIn()
	rig.open(&h)
	if err := rig.change(owner, GiveRole, RoleViewer, ""); err != nil {
		t.Fatal(err)
	}
	rig.closed(h)
	var role Role
	if rig.bearer(h.token, func(r *http.Request) { role = RoleOf(r) }); role != RoleViewer {
		t.Fatal("the token after lowering:", role)
	}
	// The owner role needs the password.
	for _, password := range []string{"", "wrong"} {
		if err := rig.change(owner, GiveRole, RoleOwner, password); !errors.Is(err, ErrCredentialPassword) {
			t.Fatal("owner role with", password, err)
		}
	}
	if err := rig.change(owner, GiveRole, RoleOwner, rig.password); err != nil {
		t.Fatal(err)
	}
	if err := rig.change(owner, RemoveWaiting, 0, ""); !errors.Is(err, ErrPersonNotFound) {
		t.Fatal("removed someone with a role:", err)
	}

	// Waiting people are bounded: the oldest who never had a role makes room.
	// One can be removed.
	now := time.Now()
	clock := now
	rig.a.now = func() time.Time { return clock }
	handles := make([]string, 0, maxWaiting+1)
	for i := range maxWaiting + 1 {
		clock = clock.Add(time.Second)
		_, handle, err := rig.a.signInPerson(identity{issuer: rig.p.URL, subject: "w" + strings.Repeat("x", i)}, false, 0)
		if !errors.Is(err, refusedWaiting) {
			t.Fatal(i, err)
		}
		handles = append(handles, handle)
	}
	rig.a.now = time.Now
	listed, err := rig.a.People()
	if err != nil {
		t.Fatal(err)
	}
	listedAs := func(subject string) bool {
		return slices.ContainsFunc(listed, func(p Person) bool { return p.Subject == subject })
	}
	first, last := "w", "w"+strings.Repeat("x", maxWaiting)
	if listedAs(first) || !listedAs("wx") || !listedAs(last) || len(listed) != maxWaiting+1 {
		t.Fatal("who made room:", len(listed), listedAs(first), listedAs("wx"), listedAs(last))
	}
	// The dropped name passed on, so a page that showed its first holder
	// cannot give the second a role.
	if handles[maxWaiting] != handles[0] {
		t.Fatal("the name was not reused:", handles[0], handles[maxWaiting])
	}
	owner.run(http.MethodPost, "/settings/people/x", func(r *http.Request) {
		r.PostForm = url.Values{"subject": {first}}
		err = rig.a.ChangePerson(r, handles[0], GiveRole, RoleViewer, "")
	})
	if !errors.Is(err, ErrPersonNotFound) {
		t.Fatal("gave a role to whoever took the name:", err)
	}
	code := owner.run(http.MethodPost, "/settings/people/x", func(r *http.Request) {
		err = rig.a.ChangePerson(r, listed[len(listed)-1].Handle, RemoveWaiting, 0, "")
	})
	if err != nil || code != http.StatusOK {
		t.Fatal("remove:", code, err)
	}
	// Those who waited a month make room.
	rig.a.now = func() time.Time { return now.Add(waitingFor + time.Hour) }
	for _, subject := range []string{"late-1", "late-2"} {
		if _, _, err := rig.a.signInPerson(identity{issuer: rig.p.URL, subject: subject}, false, 0); !errors.Is(err, refusedWaiting) {
			t.Fatal(subject, err)
		}
	}
	if listed, _ = rig.a.People(); len(listed) != 3 {
		t.Fatal("listed", len(listed))
	}
}

func TestRolesComeFromGroups(t *testing.T) {
	rig := newSSORig(t)
	owner := rig.browser()
	owner.signIn()
	rig.bob()
	if err := rig.change(owner, GiveRole, RoleViewer, ""); !errors.Is(err, ErrRoleFromProvider) {
		t.Fatal(err)
	}
}

func TestMakingATokenNeedsAFreshSignIn(t *testing.T) {
	rig := newSSORig(t)
	b := rig.browser()
	b.signIn()
	if _, err := rig.token(b, "", "fresh", RoleOwner); err != nil {
		t.Fatal(err)
	}
	real := rig.a.now
	rig.a.now = func() time.Time { return real().Add(freshFor) }
	if _, err := rig.token(b, "", "stale", RoleViewer); !errors.Is(err, ErrSignInAgain) {
		t.Fatal(err)
	}
	if _, err := rig.token(b, "wrong", "stale", RoleViewer); !errors.Is(err, ErrCredentialPassword) {
		t.Fatal(err)
	}
	if _, err := rig.token(b, rig.password, "with-password", RoleViewer); err != nil {
		t.Fatal(err)
	}
	rig.p.Claims = func(c map[string]any) { c["auth_time"] = rig.a.now().Unix() }
	b.signIn()
	secret, err := rig.token(b, "", "again", RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	// A person's tokens work only if they signed in within thirty days.
	if code := rig.bearer(secret, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	rig.a.now = func() time.Time { return real().Add(freshFor + seenFor + time.Minute) }
	if code := rig.bearer(secret, nil); code != http.StatusUnauthorized {
		t.Fatal("a token of someone not seen in a month:", code)
	}
}

func TestPeopleSeeAndRevokeTheirOwnTokens(t *testing.T) {
	rig := newSSORig(t)
	owner := rig.browser()
	owner.signIn()
	mine, err := rig.token(owner, "", "owners-token", RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	h := rig.bob()
	if _, err := rig.token(h.b, "", "too-much", RoleOwner); !errors.Is(err, ErrTokenInput) {
		t.Fatal("a deployer made an owner token:", err)
	}
	if _, err := rig.token(h.b, "", "bobs", RoleViewer); err != nil {
		t.Fatal(err)
	}
	list := func(b *browser) (tokens []Token) {
		b.run(http.MethodGet, "/settings/tokens", func(r *http.Request) { tokens, err = rig.a.Tokens(r) })
		if err != nil {
			t.Fatal(err)
		}
		return tokens
	}
	own, all := list(h.b), list(owner)
	if len(own) != 1 || own[0].Name != "bobs" || len(all) != 2 {
		t.Fatal(own, all)
	}
	revoke := func(b *browser, name string) error {
		for _, t := range all {
			if t.Name == name {
				b.run(http.MethodPost, "/settings/tokens", func(r *http.Request) { err = rig.a.RevokeToken(r, t.ID) })
			}
		}
		return err
	}
	if err := revoke(h.b, "owners-token"); !errors.Is(err, ErrTokenNotFound) {
		t.Fatal("revoked another's:", err)
	}
	if code := rig.bearer(mine, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	if err := revoke(owner, "bobs"); err != nil {
		t.Fatal(err)
	}
}

func TestPeopleSurviveARestartAndNeedAReadableDocument(t *testing.T) {
	rig := newSSORig(t)
	b := rig.browser()
	b.signIn()
	secret, err := rig.token(b, "", "script", RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	restart := func() {
		if err := rig.a.EnablePeople(rig.dir); err != nil && rig.a.people.broken != true {
			t.Fatal(err)
		}
	}
	restart()
	if code := rig.bearer(secret, nil); code != http.StatusOK {
		t.Fatal("after a restart:", code)
	}
	// Without the provider, or with another, a person's token is refused.
	kept := rig.a.oidc
	rig.a.oidc = nil
	if code := rig.bearer(secret, nil); code != http.StatusUnauthorized {
		t.Fatal("without the provider:", code)
	}
	rig.a.oidc = kept
	was := kept.issuer
	kept.issuer = "https://elsewhere.example"
	if code := rig.bearer(secret, nil); code != http.StatusUnauthorized {
		t.Fatal("with another provider:", code)
	}
	kept.issuer = was

	path := filepath.Join(rig.dir, peopleFile)
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	restart()
	next := rig.browser()
	next.ip = "192.0.2.30"
	rig.refused(next, next.signIn(), "people.json cannot be used")
	if got, _ := os.ReadFile(path); string(got) != "{" {
		t.Fatal("a damaged document was rewritten")
	}
}
