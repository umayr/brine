package auth

import (
	"errors"
	"github.com/umayr/brine/internal/store"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

var proposalRoutes = []string{
	"GET /", "GET /stacks/{host}/{name}", "GET /api/stacks", "GET /api/stacks/{host}/{name}", "GET /api/stacks/{host}/{name}/files/{filename}",
	"POST /api/stacks/{host}/{name}/up", "GET /api/containers/{id}/logs", "POST /settings/tokens", "GET /settings/tokens", "POST /settings/agents",
	"GET /metrics", "POST /logout", "POST /drafts/{id}/accept",
}

func newProposalRig(t *testing.T) (*peopleRig, func(Proposal) string) {
	t.Helper()
	rig := newPeopleRig(t)
	routes := chi.NewRouter()
	for _, route := range append(slices.Clone(proposalRoutes), keys(proposeRoutes)...) {
		method, pattern, _ := strings.Cut(route, " ")
		routes.MethodFunc(method, pattern, func(http.ResponseWriter, *http.Request) {})
	}
	rig.a.SetRoutes(routes)
	// Each name is a stack of this machine with the name as its ID, and one of
	// another host is another stack.
	rig.a.SetStacks(func(host, name string) (store.StackID, time.Time, error) {
		if host != "local" {
			name += "-on-" + host
		}
		return store.StackID(name), time.Time{}, nil
	})
	return rig, func(p Proposal) (secret string) {
		t.Helper()
		var err error
		rig.serve(rig.request(http.MethodPost, "/settings/tokens"), func(r *http.Request) {
			secret, err = rig.a.CreateProposeToken(r, rig.password, "agent", p, time.Hour)
		})
		if err != nil {
			t.Fatal(err)
		}
		return secret
	}
}

func keys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (rig *peopleRig) ask(route, stack, token string) (code int, admitted bool, who Proposer, proposes bool) {
	method, pattern, _ := strings.Cut(route, " ")
	r := httptest.NewRequest(method, strings.NewReplacer("{host}", "local", "{name}", stack, "{id}", "abc", "{filename}", "compose.pkl").Replace(pattern), nil)
	r.Header.Set("Accept", "application/json")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	} else {
		r.AddCookie(&http.Cookie{Name: SessionCookie, Value: rig.cookie})
		r.Header.Set("X-CSRF-Token", rig.csrf)
	}
	code = rig.serve(r, func(r *http.Request) {
		admitted = true
		who, proposes = ProposerOf(r.Context())
		if proposes && (OwnerAct(r.Context()) || SeesValues(r) || RoleOf(r) >= RoleViewer) {
			rig.t.Errorf("%s: a token that proposes passes for a role", route)
		}
	})
	return code, admitted, who, proposes
}

func TestAProposeTokenReachesItsRoutesOnlyAndNobodyElseDoes(t *testing.T) {
	t.Parallel()
	rig, create := newProposalRig(t)
	made := time.Now().UTC().Add(-time.Hour)
	secret := create(Proposal{Stacks: []BoundStack{{Name: "web", Made: made}}, Logs: true})
	for _, route := range proposalRoutes {
		if code, admitted, _, _ := rig.ask(route, "web", secret); admitted || code != http.StatusForbidden {
			t.Errorf("%s: %d, admitted %v", route, code, admitted)
		}
	}
	others := map[string]string{"owner's session": "", "owner's API token": rig.apiToken}
	for _, role := range []Role{RoleViewer, RoleDeployer, RoleOwner} {
		token, err := rig.create(role.String(), role, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		others[role.String()+"'s token"] = token
	}
	for _, route := range keys(proposeRoutes) {
		code, admitted, who, proposes := rig.ask(route, "web", secret)
		if !admitted || !proposes || who.Token != "agent" || !who.Logs || who.New || !who.Covers("web", made) || who.Covers("web", made.Add(1)) {
			t.Errorf("%s: %d %+v", route, code, who)
		}
		if strings.Contains(route, "{name}") {
			if code, admitted, _, _ := rig.ask(strings.Replace(route, "{host}", "edge", 1), "web", secret); admitted || code != http.StatusForbidden {
				t.Errorf("%s on another host: %d, admitted %v", route, code, admitted)
			}
			if code, admitted, _, _ := rig.ask(route, "db", secret); admitted || code != http.StatusForbidden {
				t.Errorf("%s of another stack: %d, admitted %v", route, code, admitted)
			}
		}
		for name, token := range others {
			if code, admitted, _, _ := rig.ask(route, "web", token); admitted || code != http.StatusForbidden {
				t.Errorf("%s with the %s: %d, admitted %v", route, name, code, admitted)
			}
		}
	}
	tokens, err := rig.tokens()
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range tokens {
		if (token.Name == "agent") != (token.Proposal != nil) || token.Name == "agent" && token.Role.String() != "propose" {
			t.Errorf("listed as %+v", token)
		}
	}
	if role, ok := ParseRole("propose"); ok || role != 0 {
		t.Error("propose is a role that can be given")
	}
}

func TestCreateProposeTokenRefusals(t *testing.T) {
	t.Parallel()
	rig, _ := newProposalRig(t)
	made := time.Now().UTC()
	post := rig.request(http.MethodPost, "/settings/tokens")
	try := func(password string, p Proposal) (err error) {
		rig.serve(post.Clone(post.Context()), func(r *http.Request) {
			_, err = rig.a.CreateProposeToken(r, password, "agent", p, time.Hour)
		})
		return err
	}
	many := make([]BoundStack, maxBoundStacks+1)
	for i := range many {
		many[i] = BoundStack{Name: "s" + strings.Repeat("x", i), Made: made}
	}
	for name, p := range map[string]Proposal{
		"nothing": {}, "only logs": {Logs: true}, "no date": {Stacks: []BoundStack{{Name: "web"}}}, "bad name": {Stacks: []BoundStack{{Name: "../web", Made: made}}},
		"twice": {Stacks: []BoundStack{{Name: "web", Made: made}, {Name: "web", Made: made}}}, "many": {Stacks: many},
	} {
		if err := try(rig.password, p); !errors.Is(err, ErrProposal) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := try("wrong", Proposal{New: true}); !errors.Is(err, ErrCredentialPassword) {
		t.Error(err)
	}
	// Nobody below owner makes one, and no role is made of it.
	for _, role := range []Role{RoleViewer, RoleDeployer} {
		cookie, err := rig.a.StartSession("other", role)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/settings/tokens", nil)
		r.AddCookie(&http.Cookie{Name: SessionCookie, Value: cookie})
		if _, err := rig.a.CreateProposeToken(r, rig.password, "agent", Proposal{New: true}, time.Hour); !errors.Is(err, ErrCredentialSession) {
			t.Error(role, err)
		}
	}
	if _, err := rig.create("x", rolePropose, time.Hour); !errors.Is(err, ErrTokenInput) {
		t.Error("CreateToken made one:", err)
	}
}

// A document in which the role and what it may do do not match is refused
// whole, as an earlier Brine, which knows neither, refuses it.
func TestAProposeTokenIsNeverReadAsAnotherRole(t *testing.T) {
	t.Parallel()
	rig, create := newProposalRig(t)
	secret := create(Proposal{New: true})
	path := filepath.Join(rig.dir, peopleFile)
	good := rig.document()
	if !strings.Contains(good, `"role": "propose"`) {
		t.Fatal(good)
	}
	for name, doc := range map[string]string{
		"another role":  strings.Replace(good, `"propose"`, `"owner"`, 1),
		"an odd role":   strings.Replace(good, `"propose"`, `"Propose"`, 1),
		"no proposal":   strings.Replace(good, `"new_stacks": true`, `"new_stacks": false`, 1),
		"unknown field": strings.Replace(good, `"new_stacks": true`, `"new_stacks": true, "deploy": true`, 1),
	} {
		if doc == good {
			t.Fatal(name, "did not change the document")
		}
		if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := rig.a.EnablePeople(rig.dir); !errors.Is(err, ErrTokensUnavailable) {
			t.Errorf("%s: %v", name, err)
		}
		if code, admitted, _, _ := rig.ask("GET /api/agent/stacks", "", secret); admitted || code != http.StatusUnauthorized {
			t.Errorf("%s: %d", name, code)
		}
	}
}

// Work that goes on after a request asks whether its sender may still deploy. A
// token that proposes never may, not even what a viewer may.
func TestAProposeTokenHasNoStanding(t *testing.T) {
	t.Parallel()
	rig, create := newProposalRig(t)
	deployer, err := rig.create("ci", RoleDeployer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	standing := func(token, path string, role Role) (allowed func() bool) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		rig.serve(r, func(r *http.Request) { allowed = rig.a.Standing(r, role) })
		if allowed == nil {
			t.Fatal("not admitted")
		}
		return allowed
	}
	proposer := create(Proposal{New: true})
	for _, role := range []Role{0, RoleViewer, RoleDeployer, RoleOwner} {
		if standing(proposer, "/api/agent/stacks", role)() {
			t.Errorf("a token that proposes may do what needs %d", role)
		}
	}
	may := standing(deployer, "/stacks/local/web", RoleDeployer)
	if !may() {
		t.Error("a deployer's token may not deploy")
	}
}
