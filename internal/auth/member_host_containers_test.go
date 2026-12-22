//go:build linux || darwin

package auth

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A signed-in member of any role, with a valid session, never reaches a paired
// host's containers or a host stack's plan, apply or stop and down pages: no
// change, no read.
func TestSignedInMembersAreRefusedPairedHostContainers(t *testing.T) {
	dir := credentialTestDir(t)
	a, _, _, e := NewWithCredentials(Config{}, dir)
	if e != nil {
		t.Fatal(e)
	}
	owner, _, _, e := LoadOrCreate(dir, "", "", "")
	if e != nil {
		t.Fatal(e)
	}
	useCredentialSession(t, a)
	state, d, e := a.openMembersLocked()
	if e != nil {
		t.Fatal(e)
	}
	for _, role := range []string{"viewer", "operator", "admin"} {
		stacks := []string{"media"}
		if role == "admin" {
			stacks = nil
		}
		code, e := d.invite("m-"+role, owner.User, role, stacks, a.now())
		if e != nil {
			t.Fatal(e)
		}
		if e = d.accept("m-"+role, code, "synthetic member password", a.now()); e != nil {
			t.Fatal(e)
		}
	}
	if e = d.save(state); e != nil {
		t.Fatal(e)
	}
	state.close()
	for _, member := range d.Members {
		sess := &session{memberID: member.ID, user: member.Login, memberEpoch: sha256.Sum256(member.Salt)}
		for _, tc := range []struct{ method, path string }{
			{"POST", "/web/hosts/abc/containers/def/start"}, {"POST", "/web/hosts/abc/containers/def/stop"}, {"POST", "/web/hosts/abc/containers/def/restart"},
			// A host stack's reviewed deploy, stop and down, and the rest of its
			// request flow, are the owner's alone.
			{"POST", "/web/stacks/media/host/plan"}, {"POST", "/web/stacks/media/host/apply"}, {"POST", "/web/stacks/media/host/cancel"},
			{"POST", "/web/stacks/media/host/acknowledge"}, {"POST", "/web/stacks/media/host/fence"}, {"POST", "/web/stacks/media/host/discard"},
			{"POST", "/web/stacks/media/host"}, {"GET", "/web/stacks/media/host/history"}, {"GET", "/web/stacks/media/host/status"}, {"GET", "/web/stacks/media/host/output"},
			{"GET", "/web/stacks/media/host/snapshots"},
			{"GET", "/web/host-groups/abc"}, {"GET", "/hosts/abc/containers/def"}, {"GET", "/web/hosts/abc/containers/def/logs"},
			// A shell in a container on another machine is the owner's alone.
			{"POST", "/web/hosts/abc/containers/def/console"}, {"GET", "/web/hosts/abc/containers/def/console"},
		} {
			w := httptest.NewRecorder()
			a.serveMember(w, httptest.NewRequest(tc.method, tc.path, nil), sess, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Errorf("%s reached %s %s", member.Role, tc.method, tc.path)
			}))
			if w.Code != http.StatusForbidden {
				t.Errorf("%s %s %s: %d", member.Role, tc.method, tc.path, w.Code)
			}
		}
	}
}
