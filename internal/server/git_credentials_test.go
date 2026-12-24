//go:build linux || darwin

package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/git"
)

// Only the owner's browser session, with a CSRF token, changes Git credentials,
// and no answer or audit entry repeats one.
func TestGitCredentialsAreWriteOnly(t *testing.T) {
	data := filepath.Join(backupTestRoot(t), "data")
	if err := os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	authn, creds, _, err := auth.NewWithCredentials(auth.Config{}, data)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.DataDir = data
	s := New(cfg, agent.NewLocalAgent(nil, dill.New()), nil, nil, git.New(), authn)
	owner := (&classFixture{authn: authn}).signIn(t, creds.User, creds.Password)

	const token = "synthetic-token-77c2"
	form := url.Values{"kind": {"https"}, "host": {"Forge.example.invalid:443"}, "username": {"synthetic-user"}, "token": {token}}.Encode()
	send := func(method, path, body string, change func(*http.Request)) *httptest.ResponseRecorder {
		r := fixtureRequest(method, path, body)
		change(r)
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		return w
	}
	session := func(csrf bool) func(*http.Request) {
		return func(r *http.Request) {
			r.AddCookie(owner.cookie)
			if csrf {
				r.Header.Set("X-CSRF-Token", owner.csrf)
			}
		}
	}
	saved := func() string {
		b, _ := os.ReadFile(filepath.Join(data, "git-credentials.json"))
		return string(b)
	}
	for name, refused := range map[string]func(*http.Request){
		"nobody":    func(*http.Request) {},
		"no CSRF":   session(false),
		"API token": func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+creds.APIToken) },
	} {
		for _, path := range []string{"/settings/git", "/settings/git/delete", "/settings/git/fingerprint", "/settings/git/defaults"} {
			if w := send(http.MethodPost, path, form, refused); w.Code != http.StatusForbidden && w.Code != http.StatusUnauthorized && w.Code != http.StatusFound {
				t.Errorf("%s %s: %d", name, path, w.Code)
			}
		}
		if saved() != "" {
			t.Fatalf("%s saved a credential", name)
		}
		if _, err := os.Stat(filepath.Join(data, git.SettingsName)); err == nil {
			t.Fatalf("%s saved the defaults", name)
		}
	}
	w := send(http.MethodPost, "/settings/git", form, session(true))
	if w.Header().Get("HX-Redirect") != "/settings/git" || !strings.Contains(saved(), token) {
		t.Fatal(w.Code, w.Body.String())
	}
	if info, err := os.Stat(filepath.Join(data, "git-credentials.json")); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	page := send(http.MethodGet, "/settings/git", "", session(false)).Body.String()
	if !strings.Contains(page, "forge.example.invalid") || strings.Contains(page, token) || strings.Contains(page, "synthetic-user") {
		t.Fatal(page)
	}
	log, err := os.ReadFile(s.audit.Path())
	if err != nil || !strings.Contains(string(log), "git.credential.save") || strings.Contains(string(log), token) {
		t.Fatal(string(log), err)
	}
	send(http.MethodPost, "/settings/git/delete", url.Values{"host": {"forge.example.invalid"}, "kind": {"https"}}.Encode(), session(true))
	if strings.Contains(saved(), token) {
		t.Fatal("not removed")
	}
}
