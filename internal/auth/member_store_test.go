//go:build linux || darwin

package auth

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMemberInviteCustodyAndRedemption(t *testing.T) {
	dir := credentialTestDir(t)
	now := time.Now().UTC()
	s, e := lockCredentialState(dir, false)
	if e != nil {
		t.Fatal(e)
	}
	d, e := readMembers(s)
	if e != nil {
		t.Fatal(e)
	}
	token, e := d.invite("alice", "owner", "viewer", []string{"media"}, now)
	if e != nil {
		t.Fatal(e)
	}
	if e = d.save(s); e != nil {
		t.Fatal(e)
	}
	s.close()
	read := func() []byte {
		b, e := os.ReadFile(filepath.Join(dir, "members.json"))
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	if bytes.Contains(read(), []byte(token)) {
		t.Fatal("invite stored in clear")
	}
	s, e = lockCredentialState(dir, false)
	if e != nil {
		t.Fatal(e)
	}
	defer s.close()
	d, e = readMembers(s)
	if e != nil {
		t.Fatal(e)
	}
	pw := "synthetic-fixture-password"
	if d.accept("alice", token, pw, now.Add(24*time.Hour)) == nil || d.accept("other", token, pw, now) == nil {
		t.Fatal("accepted invalid invitation")
	}
	if e = d.accept("alice", token, pw, now); e != nil {
		t.Fatal(e)
	}
	if e = d.save(s); e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(read(), []byte(pw)) {
		t.Fatal("stored password")
	}
	d, e = readMembers(s)
	if e != nil {
		t.Fatal(e)
	}
	m := d.Members[0]
	cred := loginCredential{user: m.Login, salt: m.Salt, passKey: m.Verifier}
	if !cred.verify("alice", pw) || d.accept("alice", token, pw, now) == nil {
		t.Fatal("redeemed credential/replay boundary")
	}
}
func TestMemberGrantsRejectAmbiguity(t *testing.T) {
	for _, c := range []struct {
		role   string
		stacks []string
	}{{"viewer", nil}, {"operator", []string{"a", "a"}}, {"owner", nil}, {"admin", []string{"a"}}, {"viewer", []string{"../other"}}} {
		if validMemberGrant(c.role, c.stacks) {
			t.Fatal("accepted invalid role or scope")
		}
	}
	d := memberDirectory{}
	if _, e := d.invite("owner", "Owner", "admin", nil, time.Now()); e == nil {
		t.Fatal("owner collision")
	}
}
