//go:build linux || darwin

package auth

import (
	"crypto/sha256"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMemberRemovalFencesAdmittedMutation(t *testing.T) {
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
	state, d, e := a.openMembersLocked()
	if e != nil {
		t.Fatal(e)
	}
	code, e := d.invite("operator", owner.User, "operator", []string{"media"}, a.now())
	if e != nil {
		t.Fatal(e)
	}
	if e = d.accept("operator", code, "synthetic operator password", a.now()); e != nil {
		t.Fatal(e)
	}
	if e = d.save(state); e != nil {
		t.Fatal(e)
	}
	state.close()
	member := d.Members[0]
	sess := &session{memberID: member.ID, user: member.Login, memberEpoch: sha256.Sum256(member.Salt)}
	remove := func() error {
		_, e := a.ManageCredentials(req, CredentialChange{Action: "remove_member", MemberID: member.ID, CurrentPassword: owner.Password})
		return e
	}
	entered, finish, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	request := func() *http.Request { return httptest.NewRequest("POST", "/api/stacks/media/start", nil) }
	go func() {
		defer close(done)
		a.serveMember(httptest.NewRecorder(), request(), sess, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { close(entered); <-finish }))
	}()
	select {
	case <-entered:
	case <-done:
		t.Fatal("authorized operation not admitted")
	}
	err := remove()
	close(finish)
	<-done
	if !errors.Is(err, ErrMemberOperationActive) {
		t.Fatalf("expected conflict during mutation, got %v", err)
	}
	if e = remove(); e != nil {
		t.Fatal(e)
	}
	w := httptest.NewRecorder()
	a.serveMember(w, request(), sess, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("removed member dispatched") }))
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
}
