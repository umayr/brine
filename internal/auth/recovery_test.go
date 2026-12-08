package auth

import (
	"os"
	"strings"
	"testing"
)

func TestOfflineResetPreservesLoginAndToken(t *testing.T) {
	dir := credentialTestDir(t)
	c, _, _, err := LoadOrCreate(dir, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	const next = "synthetic-new-owner-password"
	if err := ResetStoredOwnerPassword(dir, next); err != nil {
		t.Fatal(err)
	}
	a, _, _, err := NewWithCredentials(Config{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !a.login.verify(c.User, next) || a.login.verify(c.User, c.Password) {
		t.Fatal("wrong login after restart")
	}
	if _, ok := a.tokenIdentity(c.APIToken); !ok {
		t.Fatal("token changed")
	}
}

func TestOfflineResetPreservesRawToken(t *testing.T) {
	dir := credentialTestDir(t)
	path := CredentialsPath(dir)
	if err := os.WriteFile(path, []byte(`{"user":"operator","password":"old","api_token":"fixture\ud800"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ResetStoredOwnerPassword(dir, "new-fixture-password"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), `"fixture\ud800"`) {
		t.Fatal("re-encoded an unrelated token")
	}
}

func TestOfflineResetPreservesReadableSize(t *testing.T) {
	dir := credentialTestDir(t)
	path := CredentialsPath(dir)
	doc := `{"user":"u","password":"p","api_token":"` + strings.Repeat("t", 65000) + `"}`
	if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	if ResetStoredOwnerPassword(dir, strings.Repeat("<", 1024)) == nil {
		t.Fatal("published an unreadable credential file")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != doc {
		t.Fatal("original credentials not preserved")
	}
}

func TestOfflineResetRejectsIncompleteOrAmbiguousState(t *testing.T) {
	dir := credentialTestDir(t)
	path := CredentialsPath(dir)
	const next = "synthetic-new-owner-password"
	if ResetStoredOwnerPassword(dir, next) == nil {
		t.Fatal("accepted missing state")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("created missing state")
	}
	for _, doc := range []string{`{}`, `{"user":"u","password":"p"}`, `{"user":"u","password":"p","api_token":"t","extra":true}`, `{"user":"u","user":"v","password":"p","api_token":"t"}`, `{"user":"u","password":"p","api_token":"t"} {}`} {
		if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
		if ResetStoredOwnerPassword(dir, next) == nil {
			t.Fatal("accepted ambiguous document")
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != doc {
			t.Fatal("mutated rejected document")
		}
	}
}
