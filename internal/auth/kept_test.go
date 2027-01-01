package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

// kept is the Grant of a request, as it comes back from a file.
func (rig *peopleRig) kept(t *testing.T, r *http.Request) Grant {
	t.Helper()
	var g Grant
	ok := false
	if code := rig.serve(r, func(r *http.Request) { g, ok = rig.a.Grant(r.Context()) }); !ok {
		t.Fatal("no grant", code)
	}
	data, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	g = Grant{}
	if err := json.Unmarshal(data, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func (rig *peopleRig) mayDeploy(g Grant) bool {
	ctx, ok := rig.a.Resume(context.Background(), g, "", time.Time{})
	if ok {
		if role, has := ContextRole(ctx); !has || role < RoleDeployer {
			rig.t.Fatal("resumed without the role")
		}
		if _, _, ok := Who(ctx); !ok {
			rig.t.Fatal("resumed as nobody")
		}
	}
	return ok
}

func TestAKeptOwnerOrTokenMayDeployUntilItCannot(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	owner := rig.kept(t, rig.request(http.MethodGet, "/"))
	limited := rig.must("ci", Limit{Right: RightDeploy, All: true})
	bearer := func(token, path string) *http.Request {
		r := rig.request(http.MethodGet, path)
		r.Header.Del("Cookie")
		r.Header.Set("Authorization", "Bearer "+token)
		return r
	}
	ofLimited := rig.kept(t, bearer(limited, "/api/stacks"))
	personal, err := rig.create("deployer", RoleDeployer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ofPersonal := rig.kept(t, bearer(personal, "/api/stacks"))
	for name, g := range map[string]Grant{"the owner": owner, "a limited token": ofLimited, "a personal token": ofPersonal} {
		if !rig.mayDeploy(g) {
			t.Error(name, "may not deploy")
		}
	}
	tokens, err := rig.tokens()
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range tokens {
		rig.serve(rig.request(http.MethodPost, "/settings/tokens/revoke"), func(r *http.Request) {
			if err := rig.a.RevokeToken(r, token.ID); err != nil {
				t.Error(err)
			}
		})
	}
	if rig.mayDeploy(ofLimited) || rig.mayDeploy(ofPersonal) {
		t.Error("a revoked token may deploy")
	}
	if !rig.mayDeploy(owner) {
		t.Error("the owner may not deploy")
	}
	// Nothing that cannot be told is allowed.
	for name, g := range map[string]Grant{
		"nobody":                  {},
		"an unknown person":       {Method: "cookie", Person: "nobody"},
		"an unknown token":        {Method: "bearer", Token: "gone"},
		"another owner's key":     {Method: "bearer", Key: "0000000000000000"},
		"no sign-in, where asked": {Method: "none"},
	} {
		if rig.mayDeploy(g) {
			t.Error(name, "may deploy")
		}
		if _, ok := rig.a.ResumeAll(context.Background(), g); ok {
			t.Error(name, "may deploy every stack")
		}
	}
}

// Work over any stack needs someone who may deploy every stack.
func TestAKeptGrantForChosenStacksResumesNoWorkOverAll(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	resume := func(g Grant) bool { _, ok := rig.a.ResumeAll(context.Background(), g); return ok }
	owner := rig.kept(t, rig.request(http.MethodGet, "/"))
	if !resume(owner) {
		t.Fatal("the owner may not")
	}
	// A limited token is limited also where its limit is every stack.
	r := rig.request(http.MethodGet, "/api/stacks")
	r.Header.Del("Cookie")
	r.Header.Set("Authorization", "Bearer "+rig.must("ci", Limit{Right: RightDeploy, All: true}))
	if resume(rig.kept(t, r)) {
		t.Error("a limited token may")
	}
	for _, role := range []Role{RoleViewer, RoleDeployer} {
		token, err := rig.create(role.String(), role, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		r := rig.request(http.MethodGet, "/api/stacks")
		r.Header.Del("Cookie")
		r.Header.Set("Authorization", "Bearer "+token)
		if got := resume(rig.kept(t, r)); got != (role >= RoleDeployer) {
			t.Errorf("a %s token: %v", role, got)
		}
	}
}

func TestAKeptPersonMayDeployUntilDisabled(t *testing.T) {
	t.Parallel()
	rig := newSSORig(t)
	owner := rig.browser()
	owner.signIn()
	bob := rig.bob()
	token, err := rig.token(bob.b, "", "bob-script", RoleDeployer)
	if err != nil {
		t.Fatal(err)
	}
	var session, byToken Grant
	bob.b.run(http.MethodGet, "/", func(r *http.Request) { session, _ = rig.a.Grant(r.Context()) })
	rig.bearer(token, func(r *http.Request) { byToken, _ = rig.a.Grant(r.Context()) })
	may := func(g Grant) bool { _, ok := rig.a.Resume(context.Background(), g, "", time.Time{}); return ok }
	if !may(session) || !may(byToken) {
		t.Fatal("a deployer may not deploy", session, byToken)
	}
	if err := rig.change(owner, DisablePerson, 0, ""); err != nil {
		t.Fatal(err)
	}
	if may(session) || may(byToken) {
		t.Error("a disabled person may deploy")
	}
}
