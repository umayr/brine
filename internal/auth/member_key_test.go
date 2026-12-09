//go:build linux || darwin

package auth

import (
	"errors"
	"net/http/httptest"
	"testing"
)

func TestMemberReadKeyRevalidatesAssignment(t *testing.T) {
	dir := credentialTestDir(t)
	a, _, _, e := NewWithCredentials(Config{}, dir)
	if e != nil {
		t.Fatal(e)
	}
	owner, _, _, e := LoadOrCreate(dir, "", "", "")
	if e != nil {
		t.Fatal(e)
	}
	req, _ := useCredentialSession(t, a)
	s, d, e := a.openMembersLocked()
	if e != nil {
		t.Fatal(e)
	}
	code, e := d.invite("viewer", owner.User, "viewer", []string{"media"}, a.now())
	if e != nil {
		t.Fatal(e)
	}
	if e = d.accept("viewer", code, "synthetic member password", a.now()); e != nil {
		t.Fatal(e)
	}
	if e = d.save(s); e != nil {
		t.Fatal(e)
	}
	s.close()
	id := d.Members[0].ID
	issue := func(stack, scope string) (CredentialResult, error) {
		return a.ManageCredentials(req, CredentialChange{Action: CreateScopedKey, CurrentPassword: owner.Password, Subject: &MemberKeySubject{id, stack}, Scopes: []string{scope}, TTLDays: 1})
	}
	for _, bad := range [][2]string{{"private", "containers:list"}, {"media", "stacks:list"}, {"media", "recipes:list"}} {
		if _, e = issue(bad[0], bad[1]); !errors.Is(e, ErrCredentialInput) {
			t.Fatal("invalid grant", e)
		}
	}
	key, e := issue("media", "containers:list")
	if e != nil {
		t.Fatal(e)
	}
	restart, _, _, e := NewWithCredentials(Config{}, dir)
	if e != nil {
		t.Fatal(e)
	}
	check := func(method, path string, want int) {
		t.Helper()
		_, got := restart.scopedIdentity(key.Token, httptest.NewRequest(method, path, nil))
		if got != want {
			t.Fatalf("%s %s: %d != %d", method, path, got, want)
		}
	}
	path := "/api/stacks/media/containers"
	check("GET", path, 200)
	for _, p := range []string{"/api/stacks", "/api/stacks/private/containers", path + "?expand=1", "/settings/general"} {
		check("GET", p, 403)
	}
	check("POST", path, 403)
	s, d, e = a.openMembersLocked()
	if e != nil {
		t.Fatal(e)
	}
	d.Members[0].Stacks = []string{"other"}
	if e = d.save(s); e != nil {
		t.Fatal(e)
	}
	s.close()
	check("GET", path, 401)
	if _, e = a.ManageCredentials(req, CredentialChange{Action: "remove_member", MemberID: id, CurrentPassword: owner.Password}); e != nil {
		t.Fatal(e)
	}
	check("GET", path, 401)
}
