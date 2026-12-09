//go:build darwin || linux

package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"github.com/umayr/brine/internal/recoverymail"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type captureRecovery func(string, string) error

func (f captureRecovery) Send(_ context.Context, address, code string) error { return f(address, code) }

func TestMemberRecoverySaturationIsRetryable(t *testing.T) {
	a, _, _, err := NewWithCredentials(Config{}, credentialTestDir(t))
	if err != nil {
		t.Fatal(err)
	}
	a.recovery = captureRecovery(func(string, string) error { return nil })
	a.mailSlots = make(chan struct{}, 2)
	for i := 0; i < cap(a.mailSlots); i++ {
		a.mailSlots <- struct{}{}
	}
	for _, login := range []string{"operator", "not-registered"} {
		form := url.Values{"action": {"request"}, "login": {login}}
		req := httptest.NewRequest(http.MethodPost, "/recover-member", bytes.NewBufferString(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp := httptest.NewRecorder()
		a.HandleRecovery(resp, req)
		if resp.Code != http.StatusServiceUnavailable || resp.Header().Get("Retry-After") != "12" || resp.Body.String() != "try later\n" {
			t.Fatalf("saturated recovery response: %d %v %q", resp.Code, resp.Header(), resp.Body.String())
		}
	}
}

func TestMemberRecoveryBindsProofAndRevokesSession(t *testing.T) {
	dir := credentialTestDir(t)
	a, _, _, e := NewWithCredentials(Config{}, dir)
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now()
	a.now = func() time.Time { return now }
	s, d, e := a.openMembersLocked()
	if e != nil {
		t.Fatal(e)
	}
	token, e := d.invite("operator", a.login.user, "operator", []string{"media"}, now)
	if e != nil {
		t.Fatal(e)
	}
	if e = d.accept("operator", token, "synthetic old passphrase", now); e != nil {
		t.Fatal(e)
	}
	m := &d.Members[0]
	if _, e = m.issueChallenge("member@example.invalid", "reset", now); e == nil {
		t.Fatal("unverified mailbox recoverable")
	}
	v, e := m.issueChallenge("member@example.invalid", "enroll", now)
	if e != nil {
		t.Fatal(e)
	}
	if m.matchesChallenge("reset", v, now) || m.confirmMailbox(v, now.Add(10*time.Minute)) == nil {
		t.Fatal("wrong purpose or boundary accepted")
	}
	if e = m.confirmMailbox(v, now); e != nil {
		t.Fatal(e)
	}
	if m.confirmMailbox(v, now) == nil {
		t.Fatal("verification replay")
	}
	if _, e = m.issueChallenge("other@example.invalid", "reset", now); e == nil {
		t.Fatal("reset to different mailbox")
	}
	if e = d.save(s); e != nil {
		t.Fatal(e)
	}
	s.close()
	var code string
	send := captureRecovery(func(address, grant string) error {
		if code != "" || address != "member@example.invalid" {
			t.Fatal("unexpected duplicate or recipient")
		}
		a.mu.Lock()
		record, ok := a.lookupMemberLocked(m.Login)
		a.mu.Unlock()
		if !ok || !record.matchesChallenge("reset", grant, now) {
			t.Fatal("mail submitted before publication")
		}
		code = grant
		return recoverymail.ErrUnknown
	})
	if e = a.sendReset(context.Background(), m.Login, send); e != recoverymail.ErrUnknown {
		t.Fatal("lost acknowledgement not propagated")
	}
	if e = a.sendReset(context.Background(), m.Login, send); e != errMemberDenied {
		t.Fatal("live code displaced")
	}
	b, e := os.ReadFile(filepath.Join(dir, "members.json"))
	if e != nil || bytes.Contains(b, []byte(code)) || bytes.Contains(b, []byte(v)) {
		t.Fatal("unsafe stored challenge")
	}
	login := loginCredential{user: m.Login, memberID: m.ID, revision: a.login.revision, salt: m.Salt, passKey: m.Verifier}
	id, e := a.createSession(login)
	if e != nil {
		t.Fatal(e)
	}
	old := a.sessions[id]
	if old.memberEpoch != sha256.Sum256(m.Salt) {
		t.Fatal("missing session epoch")
	}
	a.memberWrites = map[string]int{m.ID: 1}
	if e = a.resetMember(m.Login, code, "new synthetic passphrase"); e != ErrMemberOperationActive {
		t.Fatal("active operation not fenced")
	}
	delete(a.memberWrites, m.ID)
	if e = a.resetMember(m.Login, code, "new synthetic passphrase"); e != nil {
		t.Fatal(e)
	}
	if a.sessions[id] != nil {
		t.Fatal("old session retained")
	}
	if _, e = a.createSession(login); e == nil {
		t.Fatal("stale login accepted")
	}
	if e = a.resetMember(m.Login, code, "another synthetic passphrase"); e == nil {
		t.Fatal("reset replay")
	}
	w := httptest.NewRecorder()
	a.serveMember(w, httptest.NewRequest("GET", "/", nil), old, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("stale session admitted") }))
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	restarted, _, _, e := NewWithCredentials(Config{}, dir)
	if e != nil {
		t.Fatal(e)
	}
	record, ok := restarted.lookupMemberLocked(m.Login)
	check := loginCredential{user: m.Login, salt: record.Salt, passKey: record.Verifier}
	if !ok || record.ID != m.ID || !record.Recovery.Verified || record.Role != "operator" || !check.verify(m.Login, "new synthetic passphrase") || check.verify(m.Login, "synthetic old passphrase") {
		t.Fatal("password or stable grant not persisted")
	}
}
