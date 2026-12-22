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

// A metrics key may be made without an end date, on the owner's explicit word;
// no other grant can get one, asked for or written into the key file by hand.
func TestOnlyAMetricsKeyMayHaveNoEndDate(t *testing.T) {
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
	call := func(c CredentialChange) (CredentialResult, error) {
		c.CurrentPassword = creds.Password
		return a.ManageCredentials(req, c)
	}
	metrics := []string{"metrics:read"}
	for name, c := range map[string]CredentialChange{
		"stacks":             {Action: CreateScopedKey, Scopes: []string{"stacks:list"}, NoExpiry: true},
		"recipes":            {Action: CreateScopedKey, Scopes: []string{"recipes:list"}, NoExpiry: true},
		"metrics and stacks": {Action: CreateScopedKey, Scopes: []string{"metrics:read", "stacks:list"}, NoExpiry: true},
		"member": {Action: CreateScopedKey, Scopes: []string{"containers:list"}, NoExpiry: true,
			Subject: &MemberKeySubject{MemberID: "aaaaaaaaaaaaaaaaaaaaaa", Stack: "media"}},
		"with a lifetime too": {Action: CreateScopedKey, Scopes: metrics, NoExpiry: true, TTLDays: 1},
		"not asked for":       {Action: CreateScopedKey, Scopes: metrics},
		"too long":            {Action: CreateScopedKey, Scopes: metrics, TTLDays: 91},
		"on a list":           {Action: ListScopedKeys, NoExpiry: true},
	} {
		if r, e := call(c); e == nil || r.Token != "" {
			t.Errorf("%s: admitted", name)
		}
	}

	made, e := call(CredentialChange{Action: CreateScopedKey, Scopes: metrics, NoExpiry: true})
	if e != nil || made.Token == "" || !made.Key.NoExpiry || !made.Key.Expires.IsZero() {
		t.Fatalf("create: %v", e)
	}
	path := filepath.Join(dir, "api-keys.json")
	saved, e := os.ReadFile(path)
	if e != nil || bytes.Contains(saved, []byte(`"expires"`)) {
		t.Fatalf("saved: %v %s", e, saved)
	}
	scrape := func(token string) int {
		t.Helper()
		fresh, _, _, e := NewWithCredentials(Config{}, dir)
		if e != nil {
			t.Fatal(e)
		}
		fresh.now = func() time.Time { return time.Now().AddDate(20, 0, 0) }
		r := httptest.NewRequest("GET", "/metrics", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		fresh.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })).ServeHTTP(w, r)
		return w.Code
	}
	if code := scrape(made.Token); code != 200 {
		t.Fatalf("years later: %d", code)
	}

	// A file edited by hand to give anything else no end date admits no key.
	for name, edit := range map[string][2]string{
		"another scope":         {`["metrics:read"]`, `["stacks:list"]`},
		"a second scope":        {`["metrics:read"]`, `["metrics:read","stacks:list"]`},
		"no date, not declared": {`,"no_expiry":true`, ``},
		"declared and dated":    {`,"no_expiry":true`, `,"expires":"2099-01-01T00:00:00Z","no_expiry":true`},
	} {
		if !bytes.Contains(saved, []byte(edit[0])) {
			t.Fatalf("%s: nothing to edit in %s", name, saved)
		}
		if e := os.WriteFile(path, bytes.Replace(saved, []byte(edit[0]), []byte(edit[1]), 1), 0o600); e != nil {
			t.Fatal(e)
		}
		if code := scrape(made.Token); code == 200 {
			t.Errorf("%s: admitted", name)
		}
		if _, e := call(CredentialChange{Action: ListScopedKeys}); e == nil {
			t.Errorf("%s: listed", name)
		}
	}
	if e := os.WriteFile(path, saved, 0o600); e != nil {
		t.Fatal(e)
	}

	// It is revoked as any other.
	list, e := call(CredentialChange{Action: ListScopedKeys})
	if e != nil || len(*list.Keys) != 1 || !(*list.Keys)[0].NoExpiry {
		t.Fatalf("list: %v", e)
	}
	if _, e := call(CredentialChange{Action: RevokeScopedKey, KeyID: made.Key.ID}); e != nil {
		t.Fatal(e)
	}
	if code := scrape(made.Token); code != 401 {
		t.Fatalf("revoked: %d", code)
	}

	// A changed owner credential ends it.
	again, e := call(CredentialChange{Action: CreateScopedKey, Scopes: metrics, NoExpiry: true})
	if e != nil {
		t.Fatal(e)
	}
	if _, e := call(CredentialChange{Action: RegenerateAPIToken}); e != nil {
		t.Fatal(e)
	}
	if code := scrape(again.Token); code != 401 {
		t.Fatalf("after a credential change: %d", code)
	}
}
