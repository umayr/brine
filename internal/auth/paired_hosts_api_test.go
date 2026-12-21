//go:build linux || darwin

package auth

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"testing"
)

// pairedHostAPI is every API request that names a paired host: reads and
// changes. Only the owner may make them.
var pairedHostAPI = []struct{ method, path string }{
	{"GET", "/api/containers?host=abc"}, {"GET", "/api/containers/def?host=abc"}, {"GET", "/api/containers/def/logs?host=abc"},
	{"POST", "/api/containers/def/start?host=abc"}, {"POST", "/api/containers/def/stop?host=abc"}, {"POST", "/api/containers/def/restart?host=abc"},
	{"POST", "/api/containers/def/stop?host=abc&emergency=true"},
	{"GET", "/api/images?host=abc"}, {"POST", "/api/images/pull?host=abc"}, {"DELETE", "/api/images/def?host=abc"},
	// A member's own stack routes do not take a host either.
	{"GET", "/api/stacks/media/containers?host=abc"}, {"POST", "/api/stacks/media/stop?host=abc"}, {"GET", "/api/stacks?host=abc"},
	// Deleting a stack that deploys to a paired host is owner-only, as any delete.
	{"DELETE", "/api/stacks/media"},
}

// A signed-in member of any role never names a paired host through the API.
// Member grants are for stacks; they follow a stack to its host with deploys
// through the agent, not before.
func TestSignedInMembersAreRefusedPairedHostsInTheAPI(t *testing.T) {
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
		// The member's own stack is admitted without a host, so the refusals
		// below are about the host.
		w := httptest.NewRecorder()
		reached := false
		a.serveMember(w, httptest.NewRequest("GET", "/api/stacks/media/containers", nil), sess, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
		if !reached {
			t.Errorf("%s did not reach its own stack: %d", member.Role, w.Code)
		}
		for _, tc := range pairedHostAPI {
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

// A scoped key, with every scope there is, never names a paired host.
func TestScopedKeysAreRefusedPairedHostsInTheAPI(t *testing.T) {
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
	c, e := a.ManageCredentials(req, CredentialChange{Action: CreateScopedKey, Scopes: []string{"stacks:list", "recipes:list"}, TTLDays: 1, CurrentPassword: creds.Password})
	if e != nil || c.Token == "" {
		t.Fatal(e)
	}
	for _, tc := range pairedHostAPI {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Header.Set("Authorization", "Bearer "+c.Token)
		w := httptest.NewRecorder()
		a.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Errorf("a scoped key reached %s %s", tc.method, tc.path)
		})).ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("scoped key %s %s: %d", tc.method, tc.path, w.Code)
		}
	}
}
