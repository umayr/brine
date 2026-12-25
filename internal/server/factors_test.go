//go:build linux || darwin

package server

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
)

func (f *classFixture) factor(t *testing.T, change auth.FactorChange) (auth.FactorResult, int) {
	t.Helper()
	body, err := json.Marshal(change)
	if err != nil {
		t.Fatal(err)
	}
	r := fixtureRequest(http.MethodPost, "/settings/second-factor", string(body))
	r.AddCookie(f.owner.cookie)
	r.Header.Set("X-CSRF-Token", f.owner.csrf)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.s.router.ServeHTTP(w, r)
	var out auth.FactorResult
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return out, w.Code
}

// oneTimeCode is what an authenticator app shows now.
func oneTimeCode(secret []byte) string {
	mac := hmac.New(sha1.New, secret)
	mac.Write(binary.BigEndian.AppendUint64(nil, uint64(time.Now().Unix()/30)))
	sum := mac.Sum(nil)
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[sum[19]&15:])&0x7fffffff%1_000_000)
}

// A sign-in between the password and the second factor opens nothing, and what
// happens to the factors is in the audit log without a secret.
func TestASignInWithoutItsSecondFactorOpensNothing(t *testing.T) {
	f := newClassFixture(t)
	dir := f.s.Config.DataDir
	if err := f.authn.EnableFactors(dir); err != nil {
		t.Fatal(err)
	}
	begun, status := f.factor(t, auth.FactorChange{Action: auth.AddCodes, Password: f.password})
	if status != http.StatusOK {
		t.Fatal("begin:", status)
	}
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(begun.Secret)
	if err != nil {
		t.Fatal(err)
	}
	code := oneTimeCode(secret)
	done, status := f.factor(t, auth.FactorChange{Action: auth.ProveFactor, Name: "Phone", Code: code})
	if status != http.StatusOK || len(done.Recovery) != 10 {
		t.Fatal("prove:", status)
	}

	post := func(path string, form url.Values, cookies ...*http.Cookie) *http.Response {
		r := fixtureRequest(http.MethodPost, path, form.Encode())
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		f.s.router.ServeHTTP(w, r)
		return w.Result()
	}
	res := post("/login", url.Values{"user": {"admin"}, "password": {f.password}})
	if len(res.Cookies()) != 1 || res.Cookies()[0].Name == auth.SessionCookie {
		t.Fatal("the password alone gave", res.Cookies())
	}
	waiting := res.Cookies()[0]
	asSession := &http.Cookie{Name: auth.SessionCookie, Value: waiting.Value}

	for _, route := range walkRoutes(t, f.s) {
		if routeClasses[route] == "public" {
			continue
		}
		method, pattern, _ := strings.Cut(route, " ")
		for name, cookies := range map[string][]*http.Cookie{"its own cookie": {waiting}, "it as a session": {asSession}, "both": {waiting, asSession}} {
			r := fixtureRequest(method, routePath(pattern), "")
			r.Header.Set("Accept", "application/json")
			for _, c := range cookies {
				r.AddCookie(c)
			}
			w := httptest.NewRecorder()
			f.s.router.ServeHTTP(w, r)
			if w.Code != http.StatusUnauthorized {
				t.Errorf("%s with %s: %d, want 401", route, name, w.Code)
			}
		}
		if f.admits(withToken(waiting.Value, method, routePath(pattern))) {
			t.Errorf("%s admits it as a token", route)
		}
	}

	if res := post("/login/factor", url.Values{"code": {"000000"}}, waiting); res.StatusCode != http.StatusUnauthorized {
		t.Fatal("wrong code:", res.StatusCode)
	}
	if res := post("/login/factor", url.Values{"code": {done.Recovery[0]}}); res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/login?again" {
		t.Fatal("a factor without a password:", res.StatusCode)
	}
	res = post("/login/factor", url.Values{"code": {done.Recovery[0]}}, waiting)
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/" {
		t.Fatal("the recovery code:", res.StatusCode)
	}

	page, err := f.s.audit.Read("", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"begin adding one-time codes":            audit.ResultAccepted,
		"add Phone":                              audit.ResultAccepted,
		"password only; second factor asked for": audit.ResultAccepted,
		"wrong one-time code":                    audit.ResultRefused,
		"recovery code":                          audit.ResultAccepted,
	}
	for _, e := range page.Entries {
		if result, ok := want[e.Object]; ok && e.Result == result && e.Actor == "admin" {
			delete(want, e.Object)
		}
	}
	if len(want) != 0 {
		t.Errorf("not in the audit log: %v", want)
	}

	// The secrets are in factors.json alone, and in no answer or listing.
	listing, err := auth.AccountInventory(dir)
	if err != nil || !strings.Contains(strings.Join(listing, "\n"), "second factor Phone") {
		t.Fatal("not listed for a backup:", listing, err)
	}
	seen := strings.Join(listing, "\n")
	for _, path := range []string{"/settings/general", "/settings/second-factor"} {
		w := httptest.NewRecorder()
		f.s.router.ServeHTTP(w, f.as(f.owner, false, http.MethodGet, path))
		if w.Code != http.StatusOK {
			t.Fatal(path, w.Code)
		}
		seen += w.Body.String()
	}
	files, err := filepath.Glob(filepath.Join(dir, "audit", "*"))
	if err != nil || len(files) == 0 {
		t.Fatal("no audit files", err)
	}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		seen += string(raw)
	}
	for _, private := range []string{begun.Secret, code, "000000", done.Recovery[0], done.Recovery[1], f.password, waiting.Value} {
		if strings.Contains(seen, private) {
			t.Errorf("%q is shown or recorded", private)
		}
	}
}

func TestSomeoneFromTheProviderIsToldWhereTheirFactorIs(t *testing.T) {
	f := newSSOServer(t)
	if err := f.authn.EnableFactors(f.s.Config.DataDir); err != nil {
		t.Fatal(err)
	}
	alice, _ := f.sso(t, "alice", "alice", "owners")
	page := f.get("/settings/general", &alice).Body.String()
	if !strings.Contains(page, "You signed in through your provider, which is where your second factor is.") || strings.Contains(page, "data-factor-action") {
		t.Error("General does not say so, or offers a change")
	}
	if w := f.get("/settings/second-factor", &alice); w.Code != http.StatusSeeOther {
		t.Error("the page that adds one opens:", w.Code)
	}
}
