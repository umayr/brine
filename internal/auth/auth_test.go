package auth

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/internal/auth/rounds"
)

func newTestAuth(t *testing.T, cfg Config) *Authenticator {
	t.Helper()
	if cfg.User == "" {
		cfg.User = "admin"
	}
	if cfg.Password == "" {
		cfg.Password = "secret"
	}
	if cfg.SessionTTL == 0 {
		cfg.SessionTTL = time.Hour
	}
	a, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a.delay = 0
	return a
}

func protectedHandler(a *Authenticator) http.Handler {
	return a.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "ok:%s", a.User(r))
	}))
}

func doLogin(t *testing.T, a *Authenticator, user, password, next string) *http.Response {
	t.Helper()
	form := url.Values{"user": {user}, "password": {password}}
	if next != "" {
		form.Set("next", next)
	}
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	a.HandleLogin(rec, req)
	return rec.Result()
}

func sessionFor(t *testing.T, a *Authenticator, c *http.Cookie) *session {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.sessions[c.Value]
	if s == nil {
		t.Fatal("session not found")
	}
	return s
}

func TestMiddlewareUnauthenticated(t *testing.T) {
	t.Parallel()
	a := newTestAuth(t, Config{})
	h := protectedHandler(a)

	// API request → JSON 401.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stacks", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("API status = %d, want 401", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Errorf("API content type = %q", ct)
	}

	// Page request → redirect to login with next.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/stacks", nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("page status = %d, want 302", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/login?next=") {
		t.Errorf("Location = %q", loc)
	}

	// HTMX request → HX-Redirect.
	req := httptest.NewRequest(http.MethodGet, "/web/stacks", nil)
	req.Header.Set("HX-Request", "true")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("HX-Redirect") != "/login" {
		t.Errorf("HTMX status=%d HX-Redirect=%q", rec.Code, rec.Header().Get("HX-Redirect"))
	}

	// Mutation without a session → 401.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/stacks", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("POST status = %d, want 401", rec.Code)
	}
}

func TestLoginSessionAndLogout(t *testing.T) {
	t.Parallel()
	a := newTestAuth(t, Config{})
	h := protectedHandler(a)

	res := doLogin(t, a, "admin", "wrong", "")
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong password status = %d, want 401", res.StatusCode)
	}
	if len(res.Cookies()) != 0 {
		t.Fatal("wrong password set a cookie")
	}

	res = doLogin(t, a, "admin", "secret", "/stacks")
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("login status = %d, want 303", res.StatusCode)
	}
	if loc := res.Header.Get("Location"); loc != "/stacks" {
		t.Errorf("login redirect = %q, want /stacks", loc)
	}
	cookies := res.Cookies()
	if len(cookies) != 1 || cookies[0].Name != SessionCookie || !cookies[0].HttpOnly {
		t.Fatalf("session cookie = %+v", cookies)
	}

	// Authenticated request carries the user.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(cookies[0])
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "ok:admin" {
		t.Fatalf("authenticated request = %d %q", rec.Code, rec.Body.String())
	}

	// Logout clears the cookie and invalidates the session.
	rec = httptest.NewRecorder()
	a.HandleLogout(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Errorf("logout status = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Errorf("request after logout = %d, want 302 to login", rec.Code)
	}
}

func TestCSRF(t *testing.T) {
	t.Parallel()
	a := newTestAuth(t, Config{})
	h := protectedHandler(a)

	res := doLogin(t, a, "admin", "secret", "")
	cookie := res.Cookies()[0]
	sess := sessionFor(t, a, cookie)

	// POST with a cookie but no token → 403.
	req := httptest.NewRequest(http.MethodPost, "/api/x", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST without CSRF = %d, want 403", rec.Code)
	}

	// Header token → allowed.
	req = httptest.NewRequest(http.MethodPost, "/api/x", nil)
	req.AddCookie(cookie)
	req.Header.Set(csrfHeader, sess.csrf)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("POST with CSRF header = %d, want 200", rec.Code)
	}

	// Form field token → allowed.
	form := url.Values{csrfField: {sess.csrf}}.Encode()
	req = httptest.NewRequest(http.MethodPost, "/api/x", strings.NewReader(form))
	req.AddCookie(cookie)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("POST with CSRF form field = %d, want 200", rec.Code)
	}

	// GET never needs CSRF.
	req = httptest.NewRequest(http.MethodGet, "/api/x", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("GET with cookie = %d, want 200", rec.Code)
	}
}

func TestBearerToken(t *testing.T) {
	t.Parallel()
	a := newTestAuth(t, Config{APIToken: "tok"})
	h := protectedHandler(a)

	req := httptest.NewRequest(http.MethodPost, "/api/x", nil)
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bearer POST = %d, want 200", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/x", nil)
	req.Header.Set("Authorization", "Bearer nope")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("bad bearer = %d, want 401", rec.Code)
	}
}

func TestNoAuth(t *testing.T) {
	t.Parallel()
	a := newTestAuth(t, Config{NoAuth: true})
	h := protectedHandler(a)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/stacks", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("no-auth POST = %d, want 200", rec.Code)
	}
}

func TestSessionExpiry(t *testing.T) {
	t.Parallel()
	a := newTestAuth(t, Config{SessionTTL: time.Minute})
	h := protectedHandler(a)
	cookie := doLogin(t, a, "admin", "secret", "").Cookies()[0]

	// The deadline itself is already expired, just as it is for a submission lease.
	expires := a.sessions[cookie.Value].expires
	a.now = func() time.Time { return expires }
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Errorf("expired session = %d, want 302 to login", rec.Code)
	}
	if _, exists := a.sessions[cookie.Value]; exists {
		t.Error("expired session was not removed")
	}
}

func TestSessionPruneAtDeadline(t *testing.T) {
	t.Parallel()
	a := newTestAuth(t, Config{SessionTTL: time.Minute})
	cookie := doLogin(t, a, "admin", "secret", "").Cookies()[0]
	sess := a.sessions[cookie.Value]
	a.now = func() time.Time { return sess.expires }
	a.mu.Lock()
	a.pruneLocked()
	a.mu.Unlock()
	select {
	case <-sess.life.Done():
	default:
		t.Fatal("pruning at expiry did not revoke the session")
	}
}

func TestLoginRateLimit(t *testing.T) {
	t.Parallel()
	a := newTestAuth(t, Config{})
	for i := range maxAttempts {
		if res := doLogin(t, a, "admin", "wrong", ""); res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("attempt %d status = %d", i, res.StatusCode)
		}
	}
	if res := doLogin(t, a, "admin", "wrong", ""); res.StatusCode != http.StatusTooManyRequests {
		t.Errorf("rate limited status = %d, want 429", res.StatusCode)
	}
	// A correct password is also blocked while the window is open.
	if res := doLogin(t, a, "admin", "secret", ""); res.StatusCode != http.StatusTooManyRequests {
		t.Errorf("rate limited correct login = %d, want 429", res.StatusCode)
	}
}

func TestConcurrentAttemptAdmissionAndReset(t *testing.T) {
	t.Parallel()
	a := newTestAuth(t, Config{})
	now := time.Unix(1000, 0)
	a.now = func() time.Time { return now }
	var admitted atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 200 {
		wg.Go(func() {
			<-start
			if a.allowAttempt("client") {
				admitted.Add(1)
			}
		})
	}
	close(start)
	wg.Wait()
	if got := admitted.Load(); got != maxAttempts {
		t.Fatalf("admitted %d, want %d", got, maxAttempts)
	}
	now = now.Add(attemptWindow - time.Nanosecond)
	if a.allowAttempt("client") {
		t.Fatal("admitted before reset")
	}
	now = now.Add(time.Nanosecond)
	if !a.allowAttempt("client") {
		t.Fatal("rejected at reset boundary")
	}
	if a.attempts["client"].count != 1 {
		t.Fatal("new window did not start at one")
	}
}

// More addresses than the table holds neither refuse a newcomer nor clear the
// other limits: only the oldest gives up its place.
func TestAFullAttemptTableRefusesNobodyNew(t *testing.T) {
	t.Parallel()
	a := newTestAuth(t, Config{})
	now := time.Unix(1000, 0)
	a.now = func() time.Time { return now }
	for i := 1; i < maxTracked; i++ {
		if !a.allowAttempt(fmt.Sprint(i)) {
			t.Fatalf("address %d rejected before capacity", i)
		}
	}
	now = now.Add(time.Second)
	for range maxAttempts {
		if !a.allowAttempt("0") {
			t.Fatal("existing address rejected before its budget was used")
		}
	}
	if !a.allowAttempt("newcomer") {
		t.Fatal("a full table refused a newcomer")
	}
	if a.allowAttempt("0") {
		t.Fatal("a full table cleared a live limit")
	}
	now = now.Add(attemptWindow)
	if !a.allowAttempt("new") {
		t.Fatal("expired entries not reclaimed")
	}
	if len(a.attempts) != maxTracked || len(a.expirations) != maxTracked {
		t.Fatalf("entries after one-slot reclamation: map=%d heap=%d", len(a.attempts), len(a.expirations))
	}
}

func TestLoginSuccessDoesNotResetBudget(t *testing.T) {
	t.Parallel()
	a := newTestAuth(t, Config{})
	if got := doLogin(t, a, "admin", "secret", "").StatusCode; got != http.StatusSeeOther {
		t.Fatalf("success: %d", got)
	}
	for i := 1; i < maxAttempts; i++ {
		if !a.allowAttempt("192.0.2.1") {
			t.Fatalf("attempt %d rejected", i)
		}
	}
	if got := doLogin(t, a, "admin", "secret", "").StatusCode; got != http.StatusTooManyRequests {
		t.Fatalf("after success: %d", got)
	}
}

func TestLoginBusyAndForwardedHeaders(t *testing.T) {
	t.Parallel()
	a := newTestAuth(t, Config{})
	for range maxConcurrentDerivations {
		a.derivations <- struct{}{}
	}
	if got := doLogin(t, a, "admin", "wrong", "").StatusCode; got != http.StatusServiceUnavailable {
		t.Fatalf("busy: %d", got)
	}
	if len(a.attempts) != 0 {
		t.Fatal("busy request consumed admission")
	}
	for range maxConcurrentDerivations {
		<-a.derivations
	}
	r := httptest.NewRequest(http.MethodPost, "/login", nil)
	r.RemoteAddr = "192.0.2.7:1234"
	r.Header.Set("X-Forwarded-For", "198.51.100.1")
	r.Header.Set("Forwarded", "for=198.51.100.2")
	if got := clientIP(r); got != "192.0.2.7" {
		t.Fatalf("client IP = %q", got)
	}
}

func TestLoginUsesSharedThemeAndEscapesInput(t *testing.T) {
	t.Parallel()
	user := `"><script>alert(1)</script>`
	a := newTestAuth(t, Config{User: user})
	form := url.Values{"user": {user}, "password": {"wrong"}, "next": {"/settings"}}
	req := httptest.NewRequest(http.MethodPost, "/login?next=/settings", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	a.HandleLogin(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("failed login status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{`src="/static/theme.js"`, `href="/static/theme.css"`, `href="/static/vendor/brine.css"`, `class="login-card"`, `<h1 class="sr-only">Sign in</h1>`, `method="post" action="/login"`, `for="user"`, `autocomplete="username"`, `for="password"`, `autocomplete="current-password"`, `role="alert"`, `name="next" value="/settings"`} {
		if !strings.Contains(body, want) {
			t.Errorf("login missing %q", want)
		}
	}
	// The name typed is kept, escaped; the password is not.
	if !strings.Contains(body, `value="&#34;&gt;&lt;script&gt;alert(1)&lt;/script&gt;"`) || strings.Contains(body, "<script>alert") || strings.Contains(body, `value="wrong"`) {
		t.Error("login must keep the typed name escaped and not reflect the password")
	}
	if strings.Index(body, "/static/theme.css") > strings.Index(body, "/static/vendor/brine.css") {
		t.Error("login theme variables must load before component styles")
	}
}

// A wrong password keeps the name in its field, and nowhere else. The answer for a
// name that exists is that of one that does not.
func TestWrongPasswordKeepsTheNameAndTellsNothingAboutIt(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	a := newTestAuth(t, Config{})
	answer := func(user string) string {
		ctx, sink := WithIdentitySink(context.Background())
		form := url.Values{"user": {user}, "password": {"wrong"}}
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		a.HandleLogin(rec, req)
		if method, name := sink.Get(); method != "" || name != "" {
			t.Errorf("a failed sign-in was recorded as %q %q", method, name)
		}
		body := rec.Body.String()
		field := `value="` + user + `" autofocus`
		if strings.Contains(body, field) || !strings.Contains(body, `value="`+user+`"`) || strings.Count(body, user) != 1 {
			t.Errorf("the name %q must stand in its field only, with the focus in Password: %s", user, body)
		}
		return fmt.Sprint(rec.Code, rec.Header(), strings.ReplaceAll(body, user, "NAME"))
	}
	if known, unknown := answer("admin"), answer("nobody-such"); known != unknown {
		t.Errorf("the answers differ:\n%s\n%s", known, unknown)
	}
	if strings.Contains(logged.String(), "nobody-such") {
		t.Errorf("the name was logged: %s", logged.String())
	}
}

// Not parallel: it raises the rounds, so that hashing is what takes the time.
func TestWrongPasswordTakesAsLongForANameThatDoesNotExist(t *testing.T) {
	password, old := rounds.Password, rounds.OldPassword
	rounds.Password, rounds.OldPassword = 60_000, 40_000
	t.Cleanup(func() { rounds.Password, rounds.OldPassword = password, old })
	a := newTestAuth(t, Config{})
	fastest := map[string]time.Duration{}
	for range maxAttempts / 2 {
		for _, user := range []string{"admin", "nobody-such"} {
			start := time.Now()
			if res := doLogin(t, a, user, "wrong", ""); res.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d", res.StatusCode)
			}
			if took := time.Since(start); fastest[user] == 0 || took < fastest[user] {
				fastest[user] = took
			}
		}
	}
	// A name that skipped the hashing would take hardly any time.
	if known, unknown := fastest["admin"], fastest["nobody-such"]; unknown < known/2 || unknown > known*2 {
		t.Errorf("a wrong password took %v for the name that exists and %v for another", known, unknown)
	}
}

func TestSafeNext(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"/stacks":             "/stacks",
		"/stacks?x=1":         "/stacks?x=1",
		"":                    "/",
		"//evil.example":      "/",
		"https://evil.io":     "/",
		"../etc/passwd":       "/",
		"javascript:alert(1)": "/",
		`/\evil.example/x`:    "/",
		`/\\evil.example`:     "/",
		`/stacks\..\x`:        "/",
		"/\t/evil.example":    "/",
		"/\n/evil.example":    "/",
		"/stacks\x00":         "/",
		"/stacks\x7f":         "/",
		"/stacks\u0085":       "/",
	}
	for in, want := range cases {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", in, got, want)
		}
	}
}

// Unlike ambient TempDir (/tmp on Linux, often a /var symlink on macOS), the
// service HOME fixture has the safe ancestry required for persistent secrets.
func credentialTestDir(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(home, ".brine-credentials-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	// Fail at fixture setup, not as a vacuous negative security assertion. Never
	// repair ambient HOME/ancestor modes or ACLs to make a fixture acceptable.
	s, err := openCredentialState(dir)
	if err != nil {
		t.Fatalf("credential fixture precondition: provision canonical ACL-free HOME ancestry (CI: scripts/ci-test-go.sh): %v", err)
	}
	s.close()
	return dir
}
