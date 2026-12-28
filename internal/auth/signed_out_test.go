package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A request whose session is gone leads to sign-in and back to the page,
// whatever asked, and nothing behind the check runs.
func TestSignedOutLeadsBack(t *testing.T) {
	t.Parallel()
	a, err := New(Config{User: "admin", Password: "correct-horse-battery"})
	if err != nil {
		t.Fatal(err)
	}
	h := a.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("reached the handler") }))
	const page = "http://brine.test/stacks/local/web?tab=variables"
	const back = "/login?next=%2Fstacks%2Flocal%2Fweb%3Ftab%3Dvariables&signedout=1"
	for _, c := range []struct {
		name, method, path string
		headers            map[string]string
		status             int
		where, marker      string
	}{
		{"navigation", "GET", "/stacks/local/web?tab=variables", nil, 302, back, ""},
		{"htmx", "POST", "/web/stacks/local/web/host/plan", map[string]string{"HX-Request": "true", "HX-Current-URL": page}, 401, back, ""},
		{"form", "POST", "/stacks/local/web/variables", map[string]string{"Referer": page, "Accept": "text/html", "Content-Type": "application/x-www-form-urlencoded", "Sec-Fetch-Mode": "navigate"}, 303, back, ""},
		{"form elsewhere's referrer stays a path", "POST", "/variables", map[string]string{"Referer": "https://evil.test//x", "Accept": "text/html", "Content-Type": "application/x-www-form-urlencoded"}, 303, "/login?signedout=1", ""},
		{"script's JSON", "GET", "/api/webhooks/", nil, 401, "", "1"},
		{"script's page read", "GET", "/web/attention/count", map[string]string{"Sec-Fetch-Mode": "cors", "Accept": "text/html"}, 401, "", "1"},
		{"script's form", "POST", "/web/stacks/local/web/host/apply", map[string]string{"Sec-Fetch-Mode": "cors", "Content-Type": "application/x-www-form-urlencoded"}, 401, "", "1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(c.method, c.path, nil)
			r.AddCookie(&http.Cookie{Name: SessionCookie, Value: "expired"})
			for k, v := range c.headers {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			where := w.Header().Get("Location") + w.Header().Get("HX-Redirect")
			if w.Code != c.status || where != c.where || w.Header().Get("Brine-Sign-In") != c.marker {
				t.Fatalf("%d, %q, %q; %s", w.Code, where, w.Header().Get("Brine-Sign-In"), w.Body)
			}
		})
	}
	// The sign-in page says what became of typed values, and keeps the way back
	// after a wrong password.
	w := httptest.NewRecorder()
	a.HandleLogin(w, httptest.NewRequest("GET", back, nil))
	if body := w.Body.String(); !strings.Contains(body, "was not saved") || !strings.Contains(body, `value="/stacks/local/web?tab=variables"`) {
		t.Fatal(body)
	}
	form := httptest.NewRequest("POST", "/login", strings.NewReader("user=admin&password=wrong&next=%2Fsettings"))
	form.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	a.HandleLogin(w, form)
	if !strings.Contains(w.Body.String(), `name="next" value="/settings"`) {
		t.Fatal(w.Body)
	}
}

// Pages of a session are not kept, so Back after sign-out asks again.
func TestSessionPagesAreNotStored(t *testing.T) {
	t.Parallel()
	a, err := New(Config{User: "admin", Password: "correct-horse-battery"})
	if err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRequest("POST", "/login", strings.NewReader("user=admin&password=correct-horse-battery"))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	a.HandleLogin(w, login)
	r := httptest.NewRequest("GET", "/stacks", nil)
	for _, c := range w.Result().Cookies() {
		r.AddCookie(c)
	}
	w = httptest.NewRecorder()
	a.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(w, r)
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("%d Cache-Control %q", w.Code, got)
	}
}

// After Settings changes the sign-in, sign-in says so in Brine's words. The
// address picks which, and none of it is shown.
func TestSignInSaysWhatWasChanged(t *testing.T) {
	t.Parallel()
	a, err := New(Config{User: "admin", Password: "correct-horse-battery"})
	if err != nil {
		t.Fatal(err)
	}
	page := func(query string) string {
		w := httptest.NewRecorder()
		a.HandleLogin(w, httptest.NewRequest("GET", "/login"+query, nil))
		return w.Body.String()
	}
	for query, want := range map[string]string{
		"?changed=password":             "Your password was changed. Sign in again.",
		"?changed=username":             "Your username was changed. Sign in again.",
		"?changed=both":                 "Your username and password were changed. Sign in again.",
		"?changed=password&signedout=1": "Your password was changed. Sign in again.",
	} {
		if body := page(query); !strings.Contains(body, want) || strings.Contains(body, "was not saved") {
			t.Errorf("%s: %s", query, body)
		}
	}
	for _, query := range []string{"", "?changed=", "?changed=Your+account+is+locked"} {
		if body := page(query); strings.Contains(body, `id="login-note"`) || strings.Contains(body, "locked") {
			t.Errorf("%q: %s", query, body)
		}
	}
}
