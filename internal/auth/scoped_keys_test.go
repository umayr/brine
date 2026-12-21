//go:build linux || darwin

package auth

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestScopedKeyLifecycle(t *testing.T) {
	dir := credentialTestDir(t)
	a, _, _, e := NewWithCredentials(Config{}, dir)
	if e != nil {
		t.Fatal(e)
	}
	creds, _, _, e := LoadOrCreate(dir, "", "", "")
	if e != nil {
		t.Fatal(e)
	}
	req, _ := useCredentialSession(t, a)
	call := func(c CredentialChange) CredentialResult {
		t.Helper()
		c.CurrentPassword = creds.Password
		r, e := a.ManageCredentials(req, c)
		if e != nil {
			t.Fatal(e)
		}
		return r
	}
	c := call(CredentialChange{Action: CreateScopedKey, Scopes: []string{"stacks:list"}, TTLDays: 1})
	if c.Token == "" || c.Key == nil {
		t.Fatal("no new credential")
	}
	list := call(CredentialChange{Action: ListScopedKeys})
	if list.Token != "" || list.Keys == nil || len(*list.Keys) != 1 || (*list.Keys)[0].ID != c.Key.ID {
		t.Fatal("incorrect key inventory")
	}
	data, e := os.ReadFile(filepath.Join(dir, "api-keys.json"))
	if e != nil || bytes.Contains(data, []byte(c.Token)) {
		t.Fatal("key custody")
	}
	restarted, _, _, e := NewWithCredentials(Config{}, dir)
	if e != nil {
		t.Fatal(e)
	}
	check := func(method, path string, want int) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Authorization", "Bearer "+c.Token)
		w := httptest.NewRecorder()
		restarted.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !Authenticated(r) || CookieAuthenticated(r) || Identity(r) != "key:"+c.Key.ID {
				t.Fatal("wrong key identity")
			}
			w.WriteHeader(200)
		})).ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s %s: %d not %d", method, path, w.Code, want)
		}
	}
	check("GET", "/api/stacks", 200)
	check("GET", "/api/stacks/", 200)
	check("GET", "/api/recipes", 403)
	check("POST", "/api/stacks", 403)
	check("GET", "/api/stacks/demo/files", 403)
	// A scoped key never runs a stack, on this machine or a host.
	for _, verb := range []string{"up", "update", "update/pull", "down", "stop", "start", "restart"} {
		check("POST", "/api/stacks/demo/"+verb, 403)
	}
	check("GET", "/settings/general", 403)
	restarted.now = func() time.Time { return c.Key.Expires }
	check("GET", "/api/stacks", 401)
	restarted.now = time.Now
	call(CredentialChange{Action: RevokeScopedKey, KeyID: c.Key.ID})
	check("GET", "/api/stacks", 401)
}
